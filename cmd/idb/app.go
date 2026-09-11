package main

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/bshi/rules_idb/idb"
)

// appCommands launch apps and put files on the target. Each drives a
// stream: launch relays the app's output, and install and add-media send
// host paths as payload frames. The unary app methods (describe, terminate,
// uninstall, approve, and so on) go through call.
var appCommands = []command{
	{"launch", "BUNDLE_ID [ARG...]", "launch an app; -wait streams its output until Ctrl-C, then terminates it (crashes the pinned companion; see LIMITATIONS.md)", runLaunch},
	{"install", "PATH", "install an app, test bundle, dylib, dSYM, or framework from a host path (crashes the pinned companion; see LIMITATIONS.md)", runInstall},
	{"add-media", "FILE...", "add photos and videos from host paths to the photo library (crashes the pinned companion; see LIMITATIONS.md)", runAddMedia},
}

func runLaunch(ctx context.Context, client idb.CompanionServiceClient, args []string) error {
	f := newFlagSet("launch", "BUNDLE_ID [ARG...]")
	wait := f.Bool("wait", false, "stream the app's stdout and stderr until the deadline or Ctrl-C, then terminate it")
	foreground := f.Bool("foreground-if-running", false, "bring a running app to the foreground instead of failing")
	debugger := f.Bool("wait-for-debugger", false, "hold the app at launch until a debugger attaches")
	var env stringList
	f.Var(&env, "env", "KEY=VALUE for the app's environment; repeat for several")
	f.Parse(args)
	if err := wantAtLeast(f, 1); err != nil {
		return err
	}
	environment, err := environment(env)
	if err != nil {
		return err
	}

	// With -wait, the stream outlives ctx: ctx ending is the cue to send
	// Stop, and the companion must still be reachable to receive it.
	// Without -wait, the stream ends after the start response, and the
	// deadline should still bound the wait for it.
	streamCtx := ctx
	if *wait {
		var cancel context.CancelFunc
		streamCtx, cancel = detached()
		defer cancel()
	}
	stream, err := client.Launch(streamCtx)
	if err != nil {
		return fmt.Errorf("launch: %w", err)
	}
	start := &idb.LaunchRequest{Control: &idb.LaunchRequest_Start_{Start: &idb.LaunchRequest_Start{
		BundleId:            f.Arg(0),
		AppArgs:             f.Args()[1:],
		Env:                 environment,
		ForegroundIfRunning: *foreground,
		WaitForDebugger:     *debugger,
		WaitFor:             *wait,
	}}}
	if err := stream.Send(start); err != nil {
		return fmt.Errorf("launch: %w", err)
	}

	// The companion answers the start with the app's pid, then, with
	// -wait, relays output until it receives Stop.
	done := make(chan error, 1)
	go func() {
		for {
			response, err := stream.Recv()
			if err == io.EOF {
				done <- nil
				return
			}
			if err != nil {
				done <- err
				return
			}
			if pid := response.GetDebugger().GetPid(); pid != 0 {
				fmt.Fprintf(os.Stderr, "idb: launched %s, pid %d\n", f.Arg(0), pid)
			}
			if output := response.GetOutput(); output != nil {
				w := os.Stdout
				if output.GetInterface() == idb.ProcessOutput_STDERR {
					w = os.Stderr
				}
				w.Write(output.GetData())
			}
		}
	}()

	if !*wait {
		if err := stream.CloseSend(); err != nil {
			return fmt.Errorf("launch: %w", err)
		}
		return describeError("launch", <-done)
	}
	return describeError("launch", untilStopped(ctx, done, func() error {
		if err := stream.Send(&idb.LaunchRequest{Control: &idb.LaunchRequest_Stop_{Stop: &idb.LaunchRequest_Stop{}}}); err != nil {
			return err
		}
		return stream.CloseSend()
	}))
}

func runInstall(ctx context.Context, client idb.CompanionServiceClient, args []string) error {
	f := newFlagSet("install", "PATH")
	kind := f.String("type", "app", "what PATH holds: app, xctest, dylib, dsym, or framework")
	debuggable := f.Bool("make-debuggable", false, "install the app so a debugger can attach")
	touch := f.Bool("override-modification-time", false, "set the installed files' modification time to now")
	skipSigning := f.Bool("skip-signing", false, "skip re-signing the bundles in a test bundle")
	f.Parse(args)
	if err := wantArgs(f, 1); err != nil {
		return err
	}
	v, err := enumValue("-type", *kind, idb.InstallRequest_Destination_value)
	if err != nil {
		return err
	}
	path, err := absolute(f.Arg(0))
	if err != nil {
		return err
	}

	stream, err := client.Install(ctx)
	if err != nil {
		return fmt.Errorf("install: %w", err)
	}
	// The companion reads the options first and the payload last. It runs
	// on this host, so it reads the file by path rather than over the
	// stream.
	requests := []*idb.InstallRequest{
		{Value: &idb.InstallRequest_Destination_{Destination: idb.InstallRequest_Destination(v)}},
	}
	if *debuggable {
		requests = append(requests, &idb.InstallRequest{Value: &idb.InstallRequest_MakeDebuggable{MakeDebuggable: true}})
	}
	if *touch {
		requests = append(requests, &idb.InstallRequest{Value: &idb.InstallRequest_OverrideModificationTime{OverrideModificationTime: true}})
	}
	if *skipSigning {
		requests = append(requests, &idb.InstallRequest{Value: &idb.InstallRequest_SkipSigningBundles{SkipSigningBundles: true}})
	}
	requests = append(requests, &idb.InstallRequest{Value: &idb.InstallRequest_Payload{Payload: filePayload(path)}})
	for _, request := range requests {
		if err := stream.Send(request); err != nil {
			// io.EOF means the companion ended the stream. The receive
			// loop below reports why.
			if err == io.EOF {
				break
			}
			return fmt.Errorf("install: %w", err)
		}
	}
	if err := stream.CloseSend(); err != nil {
		return fmt.Errorf("install: %w", err)
	}
	var last *idb.InstallResponse
	for {
		response, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("install: %w", err)
		}
		last = response
	}
	if last != nil {
		fmt.Printf("%s\t%s\n", last.GetName(), last.GetUuid())
	}
	return nil
}

func filePayload(path string) *idb.Payload {
	return &idb.Payload{Source: &idb.Payload_FilePath{FilePath: path}}
}

func runAddMedia(ctx context.Context, client idb.CompanionServiceClient, args []string) error {
	f := newFlagSet("add-media", "FILE...")
	f.Parse(args)
	if err := wantAtLeast(f, 1); err != nil {
		return err
	}
	stream, err := client.AddMedia(ctx)
	if err != nil {
		return fmt.Errorf("add-media: %w", err)
	}
	for _, file := range f.Args() {
		path, err := absolute(file)
		if err != nil {
			return err
		}
		if err := stream.Send(&idb.AddMediaRequest{Payload: filePayload(path)}); err != nil {
			// io.EOF means the companion ended the stream. CloseAndRecv
			// reports why.
			if err == io.EOF {
				break
			}
			return fmt.Errorf("add-media: %w", err)
		}
	}
	if _, err := stream.CloseAndRecv(); err != nil {
		return fmt.Errorf("add-media: %w", err)
	}
	return nil
}

func describeError(name string, err error) error {
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}
