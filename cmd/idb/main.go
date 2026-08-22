// Command idb automates an iOS simulator by providing taps, typing, and
// access to the accessibility tree. It allows automated tests to check
// changes in a real simulator without human interaction. Unlike AppleScript
// keystroke injection, this approach does not require macOS Accessibility
// permissions.
//
// The idb_companion server performs the actual work. The //:extensions.bzl
// file pins this server by its digest. This command starts a companion
// server for the target simulator, reads the port the server prints,
// communicates via its gRPC API, and then stops the server. No background
// processes remain running between command invocations.
//
//	bazel run @rules_idb//:idb -- list
//	bazel run @rules_idb//:idb -- -udid UDID tap 200 640
//	bazel run @rules_idb//:idb -- -udid UDID text alice@example.test
//	bazel run @rules_idb//:idb -- -udid UDID key 40          # Return
//	bazel run @rules_idb//:idb -- -udid UDID ax
//
// The `ax` command prints the accessibility tree, which helps callers find
// controls reliably instead of guessing coordinates. It outputs each element
// with its frame. Tapping the centre of that frame ensures a hit, regardless
// of the screen size.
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

// companionRunfile is where Bazel places the pinned binary. The companion
// finds its Resources/ directory, which holds the shim dylibs and helper
// tools, next to its own executable after it resolves symlinks. It loads
// the SwiftPM bundles from the same place. Therefore the whole archive must
// be present in the runfiles, not just this one file. The runfiles symlink
// resolves into the extracted archive, where those files are real.
const companionRunfile = "idb_companion/idb_companion"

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
		// Forward stderr. The companion writes there when it cannot reach
		// CoreSimulator, and hiding that output leaves "exit status 1" as
		// the whole diagnosis.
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

// companionPath returns the path to the pinned idb_companion binary. It uses
// the IDB_COMPANION environment variable if the caller runs this outside
// Bazel; otherwise, it finds the binary in the runfiles.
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

// dial starts an idb_companion server for the specified udid and returns a
// gRPC client connected to it. The returned function stops the server.
func dial(ctx context.Context, companion, udid string) (idb.CompanionServiceClient, func(), error) {
	// The port is 0, not the companion's default of 10882. Every invocation
	// starts a new server, so a fixed port creates a race: a second command
	// binds before the first has released the port, and fails with
	// EADDRINUSE. Port 0 makes the OS assign a free port, and the companion
	// reports the one it got.
	cmd := exec.Command(companion, "--udid", udid, "--grpc-port", "0")
	// The companion writes verbose logs to stderr and outputs a single JSON
	// line to stdout.
	cmd.Stderr = os.Stderr

	// This is an os.Pipe, not cmd.StdoutPipe. The os/exec package closes a
	// StdoutPipe inside Wait, but its documentation warns against calling
	// Wait while a read is in progress. A command timeout leaves exactly
	// that reader blocked. A separate os.Pipe closes on this code's terms,
	// and Wait never touches it.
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
	// The child process now holds the only write end of the pipe. As a result,
	// the read end will report EOF when the companion exits.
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

	// The companion server communicates using gRPC over cleartext HTTP/2.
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

// readPort reads the startup line from the companion, which formats as JSON
// (for example: {"grpc_swift_port":10882,"grpc_port":10882}). It then
// continues to drain the pipe in the background.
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

		// Keep reading from stdout for the life of the command. The
		// companion is expected to write nothing else. A future version
		// that does would fill the pipe buffer and block inside write(2),
		// and this command would hang until its timeout with nothing to
		// explain why.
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

// accessibility prints the whole-screen accessibility tree, as the JSON the
// companion provides.
//
// The request sets only the format field; the caller does any filtering.
// The vendored proto and the pinned companion come from the same upstream
// tag, so the companion honours every filter field in the request (marker,
// match_key, depth, and keys). A proto3 server ignores fields it does not
// know. If the proto were pinned ahead of the binary, a newer filter would
// silently return the whole tree instead of failing.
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

// press returns the down and up HID events for a single action.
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

// typing returns the sequence of HID key events required to type string s.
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
		// Shift stays held around the character key. Sent as its own
		// keystroke, it reaches the simulator as an action separate from
		// the letter.
		down, up := press(keyAction(usageLeftShift))[0], press(keyAction(usageLeftShift))[1]
		events = append(events, down)
		events = append(events, key...)
		events = append(events, up)
	}
	return events, nil
}

const usageLeftShift = 225

// unshifted maps a standard character to its USB HID keyboard usage code.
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

// shifted maps a shifted character (like '!') to the base character (like '1')
// that produces it when shift is held.
var shifted = map[rune]rune{
	'!': '1', '@': '2', '#': '3', '$': '4', '%': '5', '^': '6', '&': '7',
	'*': '8', '(': '9', ')': '0',
	'_': '-', '+': '=', '{': '[', '}': ']', '|': '\\', ':': ';', '"': '\'',
	'~': '`', '<': ',', '>': '.', '?': '/',
}

// usage returns the HID usage code for the rune r, whether the shift key must
// be held, and whether a code exists for r at all.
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
