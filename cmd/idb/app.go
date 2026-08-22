package main

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/bshi/rules_idb/idb"
)

// appCommands describe the target and manage the apps on it.
var appCommands = []command{
	{"describe", "", "print the target's name, OS, state, and screen size", runDescribe},
	{"screenshot", "FILE", "write a screenshot to FILE, or to stdout for \"-\"", runScreenshot},
	{"focus", "", "bring the simulator window to the front", runFocus},
	{"open-url", "URL", "open a URL on the target", runOpenURL},
	{"launch", "BUNDLE_ID [ARG...]", "launch an app; -wait streams its output until Ctrl-C, then terminates it (crashes the pinned companion; see LIMITATIONS.md)", runLaunch},
	{"terminate", "BUNDLE_ID", "terminate a running app", runTerminate},
	{"list-apps", "", "list installed apps with their process state", runListApps},
	{"install", "PATH", "install an app, test bundle, dylib, dSYM, or framework from a host path (crashes the pinned companion; see LIMITATIONS.md)", runInstall},
	{"uninstall", "BUNDLE_ID", "uninstall an app", runUninstall},
	{"approve", "BUNDLE_ID PERMISSION...", "grant photos, camera, contacts, url, location, notification, or microphone", runApprove},
	{"revoke", "BUNDLE_ID PERMISSION...", "withdraw permissions granted with approve", runRevoke},
	{"set-location", "LATITUDE LONGITUDE", "simulate a location", runSetLocation},
	{"notification", "BUNDLE_ID JSON", "deliver a push notification payload to an app", runNotification},
	{"memory-warning", "", "simulate a memory warning", runMemoryWarning},
	{"add-media", "FILE...", "add photos and videos from host paths to the photo library (crashes the pinned companion; see LIMITATIONS.md)", runAddMedia},
	{"set-preference", "NAME VALUE", "write a preference with defaults(1) semantics", runSetPreference},
	{"get-preference", "NAME", "read a preference", runGetPreference},
	{"list-locales", "", "list the locale identifiers the target accepts", runListLocales},
	{"hardware-keyboard", "on|off", "connect or disconnect the hardware keyboard", runHardwareKeyboard},
}

func runDescribe(ctx context.Context, client idb.CompanionServiceClient, args []string) error {
	f := newFlagSet("describe", "")
	diagnostics := f.Bool("diagnostics", false, "also print the target's diagnostics JSON")
	f.Parse(args)
	if err := wantArgs(f, 0); err != nil {
		return err
	}
	response, err := client.Describe(ctx, &idb.TargetDescriptionRequest{FetchDiagnostics: *diagnostics})
	if err != nil {
		return fmt.Errorf("describe: %w", err)
	}
	d := response.GetTargetDescription()
	screen := d.GetScreenDimensions()
	fmt.Printf("%s  %s  %s  %s  %s  %s\n",
		d.GetUdid(), d.GetName(), d.GetTargetType(), d.GetOsVersion(), d.GetArchitecture(), d.GetState())
	fmt.Printf("screen %dx%d points, %dx%d pixels\n",
		screen.GetWidthPoints(), screen.GetHeightPoints(), screen.GetWidth(), screen.GetHeight())
	if *diagnostics {
		os.Stdout.Write(d.GetDiagnostics())
		fmt.Println()
	}
	return nil
}

func runScreenshot(ctx context.Context, client idb.CompanionServiceClient, args []string) error {
	f := newFlagSet("screenshot", "FILE")
	f.Parse(args)
	if err := wantArgs(f, 1); err != nil {
		return err
	}
	response, err := client.Screenshot(ctx, &idb.ScreenshotRequest{})
	if err != nil {
		return fmt.Errorf("screenshot: %w", err)
	}
	if f.Arg(0) == "-" {
		_, err := os.Stdout.Write(response.GetImageData())
		return err
	}
	if err := os.WriteFile(f.Arg(0), response.GetImageData(), 0o644); err != nil {
		return fmt.Errorf("screenshot: %w", err)
	}
	return nil
}

func runFocus(ctx context.Context, client idb.CompanionServiceClient, args []string) error {
	f := newFlagSet("focus", "")
	f.Parse(args)
	if err := wantArgs(f, 0); err != nil {
		return err
	}
	return unary("focus", func() error {
		_, err := client.Focus(ctx, &idb.FocusRequest{})
		return err
	})
}

func runOpenURL(ctx context.Context, client idb.CompanionServiceClient, args []string) error {
	f := newFlagSet("open-url", "URL")
	f.Parse(args)
	if err := wantArgs(f, 1); err != nil {
		return err
	}
	return unary("open-url", func() error {
		_, err := client.OpenUrl(ctx, &idb.OpenUrlRequest{Url: f.Arg(0)})
		return err
	})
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

	// The stream outlives ctx when -wait is set: ctx ending is the cue to
	// send Stop, and the companion must still be reachable to receive it.
	streamCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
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

func runTerminate(ctx context.Context, client idb.CompanionServiceClient, args []string) error {
	f := newFlagSet("terminate", "BUNDLE_ID")
	f.Parse(args)
	if err := wantArgs(f, 1); err != nil {
		return err
	}
	return unary("terminate", func() error {
		_, err := client.Terminate(ctx, &idb.TerminateRequest{BundleId: f.Arg(0)})
		return err
	})
}

func runListApps(ctx context.Context, client idb.CompanionServiceClient, args []string) error {
	f := newFlagSet("list-apps", "")
	noState := f.Bool("no-process-state", false, "skip the process state lookup, which is slow on a busy target")
	f.Parse(args)
	if err := wantArgs(f, 0); err != nil {
		return err
	}
	response, err := client.ListApps(ctx, &idb.ListAppsRequest{SuppressProcessState: *noState})
	if err != nil {
		return fmt.Errorf("list-apps: %w", err)
	}
	for _, app := range response.GetApps() {
		fmt.Printf("%s\t%s\t%s\t%s\t%s\t%d\n",
			app.GetBundleId(), app.GetName(), app.GetInstallType(),
			app.GetProcessState(), joinArchitectures(app.GetArchitectures()), app.GetProcessIdentifier())
	}
	return nil
}

func joinArchitectures(archs []string) string {
	if len(archs) == 0 {
		return "-"
	}
	s := archs[0]
	for _, a := range archs[1:] {
		s += "," + a
	}
	return s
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

func runUninstall(ctx context.Context, client idb.CompanionServiceClient, args []string) error {
	f := newFlagSet("uninstall", "BUNDLE_ID")
	f.Parse(args)
	if err := wantArgs(f, 1); err != nil {
		return err
	}
	return unary("uninstall", func() error {
		_, err := client.Uninstall(ctx, &idb.UninstallRequest{BundleId: f.Arg(0)})
		return err
	})
}

func runApprove(ctx context.Context, client idb.CompanionServiceClient, args []string) error {
	f := newFlagSet("approve", "BUNDLE_ID PERMISSION...")
	scheme := f.String("scheme", "", "URL scheme to approve, for the url permission")
	f.Parse(args)
	if err := wantAtLeast(f, 2); err != nil {
		return err
	}
	var permissions []idb.ApproveRequest_Permission
	for _, name := range f.Args()[1:] {
		v, err := enumValue("permission", name, idb.ApproveRequest_Permission_value)
		if err != nil {
			return err
		}
		permissions = append(permissions, idb.ApproveRequest_Permission(v))
	}
	return unary("approve", func() error {
		_, err := client.Approve(ctx, &idb.ApproveRequest{BundleId: f.Arg(0), Permissions: permissions, Scheme: *scheme})
		return err
	})
}

func runRevoke(ctx context.Context, client idb.CompanionServiceClient, args []string) error {
	f := newFlagSet("revoke", "BUNDLE_ID PERMISSION...")
	scheme := f.String("scheme", "", "URL scheme to revoke, for the url permission")
	f.Parse(args)
	if err := wantAtLeast(f, 2); err != nil {
		return err
	}
	var permissions []idb.RevokeRequest_Permission
	for _, name := range f.Args()[1:] {
		v, err := enumValue("permission", name, idb.RevokeRequest_Permission_value)
		if err != nil {
			return err
		}
		permissions = append(permissions, idb.RevokeRequest_Permission(v))
	}
	return unary("revoke", func() error {
		_, err := client.Revoke(ctx, &idb.RevokeRequest{BundleId: f.Arg(0), Permissions: permissions, Scheme: *scheme})
		return err
	})
}

func runSetLocation(ctx context.Context, client idb.CompanionServiceClient, args []string) error {
	f := newFlagSet("set-location", "LATITUDE LONGITUDE")
	f.Parse(args)
	if err := wantArgs(f, 2); err != nil {
		return err
	}
	latitude, err := parseFloat("latitude", f.Arg(0))
	if err != nil {
		return err
	}
	longitude, err := parseFloat("longitude", f.Arg(1))
	if err != nil {
		return err
	}
	return unary("set-location", func() error {
		_, err := client.SetLocation(ctx, &idb.SetLocationRequest{
			Location: &idb.Location{Latitude: latitude, Longitude: longitude},
		})
		return err
	})
}

func runNotification(ctx context.Context, client idb.CompanionServiceClient, args []string) error {
	f := newFlagSet("notification", "BUNDLE_ID JSON")
	f.Parse(args)
	if err := wantArgs(f, 2); err != nil {
		return err
	}
	return unary("notification", func() error {
		_, err := client.SendNotification(ctx, &idb.SendNotificationRequest{BundleId: f.Arg(0), JsonPayload: f.Arg(1)})
		return err
	})
}

func runMemoryWarning(ctx context.Context, client idb.CompanionServiceClient, args []string) error {
	f := newFlagSet("memory-warning", "")
	f.Parse(args)
	if err := wantArgs(f, 0); err != nil {
		return err
	}
	return unary("memory-warning", func() error {
		_, err := client.SimulateMemoryWarning(ctx, &idb.SimulateMemoryWarningRequest{})
		return err
	})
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
			return fmt.Errorf("add-media: %w", err)
		}
	}
	if _, err := stream.CloseAndRecv(); err != nil {
		return fmt.Errorf("add-media: %w", err)
	}
	return nil
}

func runSetPreference(ctx context.Context, client idb.CompanionServiceClient, args []string) error {
	f := newFlagSet("set-preference", "NAME VALUE")
	domain := f.String("domain", "", "preference domain; empty means the global domain")
	valueType := f.String("type", "string", "value type, as defaults(1) spells it: string, int, float, bool, data, date, array, or dict")
	f.Parse(args)
	if err := wantArgs(f, 2); err != nil {
		return err
	}
	return unary("set-preference", func() error {
		_, err := client.Setting(ctx, &idb.SettingRequest{Setting: &idb.SettingRequest_StringSetting_{
			StringSetting: &idb.SettingRequest_StringSetting{
				Setting: idb.Setting_ANY, Name: f.Arg(0), Value: f.Arg(1), Domain: *domain, ValueType: *valueType,
			},
		}})
		return err
	})
}

func runGetPreference(ctx context.Context, client idb.CompanionServiceClient, args []string) error {
	f := newFlagSet("get-preference", "NAME")
	domain := f.String("domain", "", "preference domain; empty means the global domain")
	f.Parse(args)
	if err := wantArgs(f, 1); err != nil {
		return err
	}
	response, err := client.GetSetting(ctx, &idb.GetSettingRequest{Setting: idb.Setting_ANY, Name: f.Arg(0), Domain: *domain})
	if err != nil {
		return fmt.Errorf("get-preference: %w", err)
	}
	fmt.Println(response.GetValue())
	return nil
}

func runListLocales(ctx context.Context, client idb.CompanionServiceClient, args []string) error {
	f := newFlagSet("list-locales", "")
	f.Parse(args)
	if err := wantArgs(f, 0); err != nil {
		return err
	}
	response, err := client.ListSettings(ctx, &idb.ListSettingRequest{Setting: idb.Setting_LOCALE})
	if err != nil {
		return fmt.Errorf("list-locales: %w", err)
	}
	for _, value := range response.GetValues() {
		fmt.Println(value)
	}
	return nil
}

func runHardwareKeyboard(ctx context.Context, client idb.CompanionServiceClient, args []string) error {
	f := newFlagSet("hardware-keyboard", "on|off")
	f.Parse(args)
	if err := wantArgs(f, 1); err != nil {
		return err
	}
	var enabled bool
	switch f.Arg(0) {
	case "on":
		enabled = true
	case "off":
	default:
		return fmt.Errorf("hardware-keyboard %q: want on or off", f.Arg(0))
	}
	return unary("hardware-keyboard", func() error {
		_, err := client.Setting(ctx, &idb.SettingRequest{Setting: &idb.SettingRequest_HardwareKeyboard_{
			HardwareKeyboard: &idb.SettingRequest_HardwareKeyboard{Enabled: enabled},
		}})
		return err
	})
}

// unary runs a call that returns only an error and names it in that error.
func unary(name string, call func() error) error {
	return describeError(name, call())
}

func describeError(name string, err error) error {
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}
