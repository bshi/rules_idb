// Command idb automates an iOS simulator. It taps, types, swipes, reads the
// accessibility tree, launches apps, and takes screenshots. Automated tests
// use it to check changes in a real simulator without a person at the
// keyboard. Unlike AppleScript keystroke injection, it needs no macOS
// Accessibility permission.
//
// The idb_companion server does the work. The //:extensions.bzl file pins
// that server by digest. For every command except list, this command starts
// a companion for the target simulator, reads the port the companion prints,
// talks to it over gRPC, and stops it. No process stays running between
// commands.
//
//	bazel run @rules_idb//:idb -- list
//	bazel run @rules_idb//:idb -- tap 200 640
//	bazel run @rules_idb//:idb -- tap General
//	bazel run @rules_idb//:idb -- text alice@example.test
//	bazel run @rules_idb//:idb -- key 40          # Return
//	bazel run @rules_idb//:idb -- swipe 200 600 200 200
//	bazel run @rules_idb//:idb -- ax
//	bazel run @rules_idb//:idb -- call describe
//	bazel run @rules_idb//:idb -- call -raw image_data screenshot > out.png
//
// Run the command with no arguments to list every command. Each command
// accepts -h and prints its own flags.
//
// The named commands cover what a raw request cannot express: the touch
// and keyboard event sequences, the streams that start, drain, and stop,
// and the accessibility commands that take a point or a marker. Every
// unary method is reachable through call, which takes a textproto request.
// The sessions that must outlive a single command (debugserver, dap, repl,
// instruments, and xctrace) are absent.
//
// The pinned companion crashes on every client-streaming call that reads
// more than one request frame: install, add-media, push, record,
// video-stream, tail, and launch -wait. Its requiredNext helper makes a new
// iterator per read, and the NIO request stream allows only one. Those
// commands send the same frames the upstream client sends, so they start
// working when the pin moves to a companion with the fix. LIMITATIONS.md
// explains the crash and the alternatives.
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
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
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

// options holds the global flags. Every command reads them through run.
type options struct {
	udid     string
	only     string
	logLevel string
}

// command is one subcommand. run receives the arguments after the command
// name and parses its own flags.
type command struct {
	name    string
	args    string
	summary string
	run     func(ctx context.Context, client idb.CompanionServiceClient, args []string) error
}

// group is a titled set of commands for the usage text.
type group struct {
	title    string
	commands []command
}

// groups lists every command in the order the usage text prints them. The
// list and call commands are absent: list needs no server, and call needs
// the connection rather than the typed client. run handles both first.
var groups = []group{
	{"Touch and keyboard", hidCommands},
	{"Accessibility", axCommands},
	{"Apps", appCommands},
	{"Streams (run until the deadline or Ctrl-C)", streamCommands},
	{"Files on the target", fileCommands},
}

func main() {
	log.SetFlags(0)
	log.SetPrefix("idb: ")

	flag.Usage = printUsage
	udid := flag.String("udid", "booted", "simulator UDID. \"booted\" picks the single booted simulator; \"only\" picks the single simulator of any state")
	timeout := flag.Duration("timeout", 60*time.Second, "deadline for the whole command; streaming commands run until it passes")
	logLevel := flag.String("log-level", "info", "companion log level on stderr: info or debug")
	only := flag.String("only", "simulator", "target kinds the companion considers: simulator, device, or \"\" for both")
	flag.Parse()

	if flag.NArg() == 0 {
		printUsage()
		os.Exit(2)
	}

	// Ctrl-C ends the context. Streaming commands send their stop message
	// on that signal, so a recording still reaches its file. A second
	// Ctrl-C kills the process: once the first signal ends the context,
	// the goroutine unregisters the handler, which restores the default
	// exit. NotifyContext alone would swallow every later signal.
	signalCtx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()
	go func() {
		<-signalCtx.Done()
		stopSignals()
	}()
	ctx, cancel := context.WithTimeout(signalCtx, *timeout)
	defer cancel()

	opts := options{udid: *udid, only: *only, logLevel: *logLevel}
	if err := run(ctx, opts, flag.Arg(0), flag.Args()[1:]); err != nil {
		log.Fatal(err)
	}
}

func printUsage() {
	w := flag.CommandLine.Output()
	fmt.Fprintln(w, "usage: idb [flags] COMMAND [command flags] [arguments]")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Flags:")
	flag.PrintDefaults()
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Commands (each accepts -h):")
	width := len("call " + callArgs)
	for _, g := range groups {
		for _, c := range g.commands {
			if n := len(c.name + " " + c.args); n > width {
				width = n
			}
		}
	}
	fmt.Fprintf(w, "  %-*s %s\n", width, "list", "print every simulator and device on this host")
	fmt.Fprintf(w, "  %-*s %s\n", width, "call "+callArgs, callSummary)
	for _, g := range groups {
		fmt.Fprintf(w, "\n%s:\n", g.title)
		for _, c := range g.commands {
			fmt.Fprintf(w, "  %-*s %s\n", width, strings.TrimSpace(c.name+" "+c.args), c.summary)
		}
	}
}

func lookup(name string) (command, bool) {
	for _, g := range groups {
		for _, c := range g.commands {
			if c.name == name {
				return c, true
			}
		}
	}
	return command{}, false
}

func run(ctx context.Context, opts options, name string, args []string) error {
	companion, err := companionPath()
	if err != nil {
		return err
	}

	// list needs no server: the companion answers it and exits.
	if name == "list" {
		list := exec.CommandContext(ctx, companion, append([]string{"--list", "1"}, onlyArgs(opts)...)...)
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

	// A help request needs no companion. The command's flag set exits
	// inside Parse on -h, before it touches the client, so a nil client is
	// safe here. call with no arguments lists its methods from the proto
	// descriptors, which needs no companion either.
	var cmd command
	if name == "call" {
		if len(args) == 0 || wantsHelp(args) {
			return runCall(ctx, nil, args)
		}
	} else {
		var ok bool
		cmd, ok = lookup(name)
		if !ok {
			return fmt.Errorf("unknown command %q; run idb with no arguments for the list", name)
		}
		if wantsHelp(args) {
			return cmd.run(ctx, nil, args)
		}
	}
	if opts.udid == "" {
		return fmt.Errorf("%s needs -udid", name)
	}

	conn, stop, err := dial(ctx, companion, opts)
	if err != nil {
		return err
	}
	defer stop()

	if name == "call" {
		return runCall(ctx, conn, args)
	}
	return cmd.run(ctx, idb.NewCompanionServiceClient(conn), args)
}

func wantsHelp(args []string) bool {
	for _, arg := range args {
		switch arg {
		case "-h", "-help", "--help":
			return true
		}
		if !strings.HasPrefix(arg, "-") {
			return false
		}
	}
	return false
}

// onlyArgs returns the companion's --only flag, or nothing when the caller
// asked for every target kind.
func onlyArgs(opts options) []string {
	if opts.only == "" {
		return nil
	}
	return []string{"--only", opts.only}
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

// dial starts an idb_companion server for the target and returns a gRPC
// connection to it. The returned function stops the server.
func dial(ctx context.Context, companion string, opts options) (*grpc.ClientConn, func(), error) {
	// The port is 0, not the companion's default of 10882. Every invocation
	// starts a new server, so a fixed port creates a race: a second command
	// binds before the first has released the port, and fails with
	// EADDRINUSE. Port 0 makes the OS assign a free port, and the companion
	// reports the one it got.
	//
	// --only limits the target sets the companion builds. Without it, the
	// companion also loads the device frameworks and waits up to five
	// seconds for a device to appear before it resolves "booted" or "only".
	args := []string{"--udid", opts.udid, "--grpc-port", "0", "--log-level", opts.logLevel}
	args = append(args, onlyArgs(opts)...)
	cmd := exec.Command(companion, args...)
	// The companion writes its logs to stderr and a single JSON line to
	// stdout.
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

	// The companion server speaks gRPC over cleartext HTTP/2.
	conn, err = grpc.NewClient(
		fmt.Sprintf("127.0.0.1:%d", port),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		stop()
		return nil, nil, fmt.Errorf("connect to companion: %w", err)
	}
	return conn, stop, nil
}

// readPort reads the startup line from the companion, which is JSON (for
// example: {"grpc_swift_port":10882,"grpc_port":10882}). It then keeps
// draining the pipe in the background.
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

// Shared flag and argument helpers.

// newFlagSet returns a flag set for one command. The usage line names the
// command and its positional arguments.
func newFlagSet(name, args string) *flag.FlagSet {
	f := flag.NewFlagSet(name, flag.ExitOnError)
	f.Usage = func() {
		fmt.Fprintf(f.Output(), "usage: idb [-udid UDID] %s [flags] %s\n", name, args)
		f.PrintDefaults()
	}
	return f
}

// stringList is a repeatable string flag.
type stringList []string

func (l *stringList) String() string { return strings.Join(*l, ",") }

func (l *stringList) Set(s string) error {
	*l = append(*l, s)
	return nil
}

// wantArgs returns an error unless the positional argument count is n.
func wantArgs(f *flag.FlagSet, n int) error {
	if f.NArg() != n {
		return fmt.Errorf("%s wants %d argument(s), got %d", f.Name(), n, f.NArg())
	}
	return nil
}

// wantAtLeast returns an error unless there are at least n positional
// arguments.
func wantAtLeast(f *flag.FlagSet, n int) error {
	if f.NArg() < n {
		return fmt.Errorf("%s wants at least %d argument(s), got %d", f.Name(), n, f.NArg())
	}
	return nil
}

func parseFloat(name, s string) (float64, error) {
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", name, err)
	}
	return v, nil
}

func parsePoint(xs, ys string) (*idb.Point, error) {
	x, err := parseFloat("x", xs)
	if err != nil {
		return nil, err
	}
	y, err := parseFloat("y", ys)
	if err != nil {
		return nil, err
	}
	return &idb.Point{X: x, Y: y}, nil
}

// environment parses repeated KEY=VALUE flags into a map.
func environment(pairs []string) (map[string]string, error) {
	env := make(map[string]string, len(pairs))
	for _, pair := range pairs {
		key, value, ok := strings.Cut(pair, "=")
		if !ok {
			return nil, fmt.Errorf("-env %q: want KEY=VALUE", pair)
		}
		env[key] = value
	}
	return env, nil
}

// enumValue maps a flag spelling like "side-button" onto a proto enum
// value, given the enum's generated name-to-value table. Spellings are
// case-insensitive and accept "-" for "_".
func enumValue(flagName, spelling string, table map[string]int32) (int32, error) {
	key := strings.ToUpper(strings.ReplaceAll(spelling, "-", "_"))
	if v, ok := table[key]; ok {
		return v, nil
	}
	names := make([]string, 0, len(table))
	for name := range table {
		names = append(names, strings.ToLower(strings.ReplaceAll(name, "_", "-")))
	}
	return 0, fmt.Errorf("%s %q: want one of %s", flagName, spelling, strings.Join(sorted(names), ", "))
}

func sorted(s []string) []string {
	sort.Strings(s)
	return s
}

// absolute returns the absolute form of a host path. The companion runs on
// this host, so it resolves paths itself, but it does so from its own
// working directory rather than the caller's.
func absolute(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("%s: %w", path, err)
	}
	return abs, nil
}
