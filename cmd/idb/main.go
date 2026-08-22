// Command idb drives an iOS simulator: taps, typing, and the accessibility
// tree. It exists so a change to an iOS app can be checked in a real simulator
// without a person at the keyboard, and without granting anything the
// Accessibility permission that AppleScript keystroke injection needs.
//
// The work is done by idb_companion, a server //:extensions.bzl pins by digest.
// This command starts one for the target, reads the port it prints, speaks its
// gRPC API, and stops it again. Nothing stays running between invocations.
//
//	bazel run @rules_idb//:idb -- list
//	bazel run @rules_idb//:idb -- -udid UDID tap 200 640
//	bazel run @rules_idb//:idb -- -udid UDID text alice@example.test
//	bazel run @rules_idb//:idb -- -udid UDID key 40          # Return
//	bazel run @rules_idb//:idb -- -udid UDID ax
//
// The accessibility tree is how a caller finds a control rather than guessing
// at coordinates: `ax` prints each element with its frame, and a tap at the
// centre of that frame hits it whatever the screen size.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/bazelbuild/rules_go/go/runfiles"
	"github.com/bshi/rules_idb/idb"
)

// companionRunfile is where Bazel puts the pinned binary. The frameworks it
// loads sit beside it, reached through an @executable_path/../Frameworks rpath,
// so the whole tree has to be in the runfiles and not just this one file.
const companionRunfile = "idb_companion/bin/idb_companion"

func main() {
	log.SetFlags(0)
	log.SetPrefix("idb: ")

	udid := flag.String("udid", "", "simulator UDID; \"only\" picks the single booted one")
	timeout := flag.Duration("timeout", 60*time.Second, "deadline for the whole command")
	flag.Parse()

	if flag.NArg() == 0 {
		flag.Usage()
		log.Fatal("no command; want one of list, describe, tap, text, key, ax")
	}

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	if err := run(ctx, *udid, flag.Arg(0), flag.Args()[1:]); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context, udid, command string, args []string) error {
	companion, err := companionPath()
	if err != nil {
		return err
	}

	// list needs no server: the companion answers it and exits.
	if command == "list" {
		list := exec.CommandContext(ctx, companion, "--list", "1")
		// Forward stderr. The companion explains itself there when it cannot
		// reach CoreSimulator, and swallowing it leaves "exit status 1" as the
		// whole diagnosis.
		list.Stderr = os.Stderr
		out, err := list.Output()
		if err != nil {
			return fmt.Errorf("list: %w", err)
		}
		os.Stdout.Write(out)
		return nil
	}

	if udid == "" {
		return fmt.Errorf("%s needs -udid", command)
	}

	client, stop, err := dial(ctx, companion, udid)
	if err != nil {
		return err
	}
	defer stop()

	switch command {
	case "describe":
		return describe(ctx, client)
	case "ax":
		return accessibility(ctx, client)
	case "tap":
		if len(args) != 2 {
			return fmt.Errorf("tap wants x and y, got %d arguments", len(args))
		}
		x, err := strconv.ParseFloat(args[0], 64)
		if err != nil {
			return fmt.Errorf("tap x: %w", err)
		}
		y, err := strconv.ParseFloat(args[1], 64)
		if err != nil {
			return fmt.Errorf("tap y: %w", err)
		}
		return send(ctx, client, tap(x, y))
	case "text":
		if len(args) != 1 {
			return fmt.Errorf("text wants one string, got %d arguments", len(args))
		}
		events, err := typing(args[0])
		if err != nil {
			return err
		}
		return send(ctx, client, events)
	case "key":
		if len(args) != 1 {
			return fmt.Errorf("key wants one HID usage code, got %d arguments", len(args))
		}
		code, err := strconv.ParseUint(args[0], 10, 64)
		if err != nil {
			return fmt.Errorf("key: %w", err)
		}
		return send(ctx, client, press(keyAction(code)))
	default:
		return fmt.Errorf("unknown command %q", command)
	}
}

// companionPath returns the pinned idb_companion, from the runfiles or from
// IDB_COMPANION when the caller runs this outside Bazel.
func companionPath() (string, error) {
	if path := os.Getenv("IDB_COMPANION"); path != "" {
		return path, nil
	}
	path, err := runfiles.Rlocation(companionRunfile)
	if err != nil {
		return "", fmt.Errorf("locate idb_companion: %w", err)
	}
	return path, nil
}

// dial starts a companion for udid and returns a client for it. The returned
// function stops the companion.
func dial(ctx context.Context, companion, udid string) (idb.CompanionServiceClient, func(), error) {
	// Port 0, not the companion's default of 10882. Every invocation starts a
	// server, so a fixed port makes two commands in a row race: the second
	// binds before the first has released, and fails with EADDRINUSE. The
	// companion reports the port it got, which is the only port anyone needs.
	cmd := exec.Command(companion, "--udid", udid, "--grpc-port", "0")
	// The companion is chatty on stderr and writes a line of JSON to stdout.
	cmd.Stderr = os.Stderr

	// An os.Pipe rather than cmd.StdoutPipe: os/exec closes a StdoutPipe inside
	// Wait, and the docs say it is wrong to call Wait while a read is still in
	// flight. A timeout leaves exactly that reader blocked, so the pipe here is
	// ours to close, and Wait never touches it.
	reader, writer, err := os.Pipe()
	if err != nil {
		return nil, nil, fmt.Errorf("companion stdout: %w", err)
	}
	cmd.Stdout = writer
	if err := cmd.Start(); err != nil {
		reader.Close()
		writer.Close()
		return nil, nil, fmt.Errorf("start companion: %w", err)
	}
	// The child holds the only write end now, so the read end reports EOF when
	// the companion exits.
	writer.Close()

	var conn *grpc.ClientConn
	stop := func() {
		if conn != nil {
			conn.Close()
		}
		if cmd.Process != nil {
			cmd.Process.Kill()
		}
		cmd.Wait()
		reader.Close()
	}

	port, err := readPort(ctx, reader)
	if err != nil {
		stop()
		return nil, nil, err
	}

	// The companion serves gRPC over cleartext HTTP/2.
	conn, err = grpc.NewClient(
		fmt.Sprintf("127.0.0.1:%d", port),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		stop()
		return nil, nil, fmt.Errorf("connect to companion: %w", err)
	}
	return idb.NewCompanionServiceClient(conn), stop, nil
}

// readPort reads the companion's startup line, which is JSON like
// {"grpc_swift_port":10882,"grpc_port":10882}, and then keeps the pipe drained.
func readPort(ctx context.Context, stdout io.Reader) (int, error) {
	type startup struct {
		GRPCPort int `json:"grpc_port"`
	}

	lines := make(chan string, 1)
	errs := make(chan error, 1)
	go func() {
		buffered := bufio.NewReader(stdout)
		line, err := buffered.ReadString('\n')
		if err != nil {
			if err == io.EOF {
				errs <- fmt.Errorf("companion exited before it reported a port")
				return
			}
			errs <- err
			return
		}
		lines <- strings.TrimSpace(line)

		// Keep reading for the life of the command. The companion is expected
		// to say nothing more on stdout, but a version that does would fill the
		// pipe buffer and block inside write(2), and the command would hang
		// until its deadline with nothing to explain why.
		io.Copy(io.Discard, buffered)
	}()

	select {
	case <-ctx.Done():
		return 0, fmt.Errorf("waiting for the companion to start: %w", ctx.Err())
	case err := <-errs:
		return 0, fmt.Errorf("read companion port: %w", err)
	case line := <-lines:
		var s startup
		if err := json.Unmarshal([]byte(line), &s); err != nil {
			return 0, fmt.Errorf("companion said %q, want a JSON port line: %w", line, err)
		}
		if s.GRPCPort == 0 {
			return 0, fmt.Errorf("companion said %q, want a grpc_port", line)
		}
		return s.GRPCPort, nil
	}
}

func describe(ctx context.Context, client idb.CompanionServiceClient) error {
	response, err := client.Describe(ctx, &idb.TargetDescriptionRequest{})
	if err != nil {
		return fmt.Errorf("describe: %w", err)
	}
	d := response.GetTargetDescription()
	screen := d.GetScreenDimensions()
	fmt.Printf("%s  %s  %s  %s\n", d.GetUdid(), d.GetName(), d.GetOsVersion(), d.GetState())
	fmt.Printf("screen %dx%d points, %dx%d pixels\n",
		screen.GetWidthPoints(), screen.GetHeightPoints(), screen.GetWidth(), screen.GetHeight())
	return nil
}

// accessibility prints the whole-screen accessibility tree as the companion's
// own JSON.
//
// The request carries only the format. The vendored proto also has marker,
// match_key, depth and keys fields, but those postdate the pinned companion,
// which ignores what it does not know: a filter set here would silently return
// the whole tree instead. Filter in the caller.
func accessibility(ctx context.Context, client idb.CompanionServiceClient) error {
	response, err := client.AccessibilityInfo(ctx, &idb.AccessibilityInfoRequest{
		Format: idb.AccessibilityInfoRequest_NESTED,
	})
	if err != nil {
		return fmt.Errorf("accessibility info: %w", err)
	}
	fmt.Println(response.GetJson())
	return nil
}

func send(ctx context.Context, client idb.CompanionServiceClient, events []*idb.HIDEvent) error {
	stream, err := client.Hid(ctx)
	if err != nil {
		return fmt.Errorf("hid: %w", err)
	}
	for _, event := range events {
		if err := stream.Send(event); err != nil {
			return fmt.Errorf("send hid event: %w", err)
		}
	}
	if _, err := stream.CloseAndRecv(); err != nil {
		return fmt.Errorf("hid: %w", err)
	}
	return nil
}

func touchAction(x, y float64) *idb.HIDEvent_HIDPressAction {
	return &idb.HIDEvent_HIDPressAction{
		Action: &idb.HIDEvent_HIDPressAction_Touch{
			Touch: &idb.HIDEvent_HIDTouch{Point: &idb.Point{X: x, Y: y}},
		},
	}
}

func keyAction(code uint64) *idb.HIDEvent_HIDPressAction {
	return &idb.HIDEvent_HIDPressAction{
		Action: &idb.HIDEvent_HIDPressAction_Key{
			Key: &idb.HIDEvent_HIDKey{Keycode: code},
		},
	}
}

// press returns the down and up events for one action.
func press(action *idb.HIDEvent_HIDPressAction) []*idb.HIDEvent {
	event := func(direction idb.HIDEvent_HIDDirection) *idb.HIDEvent {
		return &idb.HIDEvent{Event: &idb.HIDEvent_Press{
			Press: &idb.HIDEvent_HIDPress{Action: action, Direction: direction},
		}}
	}
	return []*idb.HIDEvent{event(idb.HIDEvent_DOWN), event(idb.HIDEvent_UP)}
}

func tap(x, y float64) []*idb.HIDEvent {
	return press(touchAction(x, y))
}

// typing returns the key events that type s.
func typing(s string) ([]*idb.HIDEvent, error) {
	var events []*idb.HIDEvent
	for _, r := range s {
		code, shifted, ok := usage(r)
		if !ok {
			return nil, fmt.Errorf("cannot type %q: no HID usage code for it", r)
		}
		key := press(keyAction(code))
		if !shifted {
			events = append(events, key...)
			continue
		}
		// Hold shift around the key, rather than pressing it as its own
		// keystroke, or the simulator sees shift and the letter apart.
		down, up := press(keyAction(usageLeftShift))[0], press(keyAction(usageLeftShift))[1]
		events = append(events, down)
		events = append(events, key...)
		events = append(events, up)
	}
	return events, nil
}

const usageLeftShift = 225

// unshifted maps a character to its USB HID keyboard usage code.
var unshifted = map[rune]uint64{
	'a': 4, 'b': 5, 'c': 6, 'd': 7, 'e': 8, 'f': 9, 'g': 10, 'h': 11, 'i': 12,
	'j': 13, 'k': 14, 'l': 15, 'm': 16, 'n': 17, 'o': 18, 'p': 19, 'q': 20,
	'r': 21, 's': 22, 't': 23, 'u': 24, 'v': 25, 'w': 26, 'x': 27, 'y': 28,
	'z': 29,
	'1': 30, '2': 31, '3': 32, '4': 33, '5': 34, '6': 35, '7': 36, '8': 37,
	'9': 38, '0': 39,
	'\n': 40, '\t': 43, ' ': 44,
	'-': 45, '=': 46, '[': 47, ']': 48, '\\': 49, ';': 51, '\'': 52, '`': 53,
	',': 54, '.': 55, '/': 56,
}

// shifted maps a character to the unshifted character typed with shift held.
var shifted = map[rune]rune{
	'!': '1', '@': '2', '#': '3', '$': '4', '%': '5', '^': '6', '&': '7',
	'*': '8', '(': '9', ')': '0',
	'_': '-', '+': '=', '{': '[', '}': ']', '|': '\\', ':': ';', '"': '\'',
	'~': '`', '<': ',', '>': '.', '?': '/',
}

// usage returns the HID usage code for r and whether shift must be held.
func usage(r rune) (code uint64, withShift bool, ok bool) {
	if code, ok := unshifted[r]; ok {
		return code, false, true
	}
	if r >= 'A' && r <= 'Z' {
		return unshifted[r-'A'+'a'], true, true
	}
	if base, ok := shifted[r]; ok {
		return unshifted[base], true, true
	}
	return 0, false, false
}
