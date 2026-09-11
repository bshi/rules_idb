package main

import (
	"context"
	"flag"
	"fmt"
	"io"

	"github.com/bshi/rules_idb/idb"
)

// fileCommands copy files between the host and the target's containers: an
// app's sandbox, the root of the simulator's file system, the media
// library, and so on. Both stream. The unary file methods (ls, mkdir, mv,
// rm) go through call.
var fileCommands = []command{
	{"pull", "SOURCE DIRECTORY", "copy a file from a container into a host directory", runPull},
	{"push", "SOURCE... DESTINATION", "copy host files into a container (crashes the pinned companion; see LIMITATIONS.md)", runPush},
}

// containerFlags adds -container and -bundle-id to f. The returned function
// builds the container after f.Parse. A -bundle-id without a -container
// means the app's own container.
func containerFlags(f *flag.FlagSet) func() (*idb.FileContainer, error) {
	kind := f.String("container", "", "container kind: root, application, media, crashes, group-container, application-container, auxillary, and others; empty means application when -bundle-id is set, else root")
	bundleID := f.String("bundle-id", "", "app the container belongs to")
	return func() (*idb.FileContainer, error) {
		spelling := *kind
		if spelling == "" {
			spelling = "root"
			if *bundleID != "" {
				spelling = "application"
			}
		}
		v, err := enumValue("-container", spelling, idb.FileContainer_Kind_value)
		if err != nil {
			return nil, err
		}
		return &idb.FileContainer{Kind: idb.FileContainer_Kind(v), BundleId: *bundleID}, nil
	}
}

func runPull(ctx context.Context, client idb.CompanionServiceClient, args []string) error {
	f := newFlagSet("pull", "SOURCE DIRECTORY")
	container := containerFlags(f)
	f.Parse(args)
	if err := wantArgs(f, 2); err != nil {
		return err
	}
	c, err := container()
	if err != nil {
		return err
	}
	destination, err := absolute(f.Arg(1))
	if err != nil {
		return err
	}
	// With a destination set, the companion copies the file itself and
	// answers with the new path. Without one it would stream a tar. The
	// destination is a directory: the companion creates it if needed and
	// keeps the source's base name.
	stream, err := client.Pull(ctx, &idb.PullRequest{SrcPath: f.Arg(0), DstPath: destination, Container: c})
	if err != nil {
		return fmt.Errorf("pull: %w", err)
	}
	for {
		if _, err := stream.Recv(); err != nil {
			if err == io.EOF {
				return nil
			}
			return fmt.Errorf("pull: %w", err)
		}
	}
}

func runPush(ctx context.Context, client idb.CompanionServiceClient, args []string) error {
	f := newFlagSet("push", "SOURCE... DESTINATION")
	container := containerFlags(f)
	f.Parse(args)
	if err := wantAtLeast(f, 2); err != nil {
		return err
	}
	c, err := container()
	if err != nil {
		return err
	}
	stream, err := client.Push(ctx)
	if err != nil {
		return fmt.Errorf("push: %w", err)
	}
	// The companion reads the destination first and the payloads after it.
	n := f.NArg()
	requests := []*idb.PushRequest{
		{Value: &idb.PushRequest_Inner_{Inner: &idb.PushRequest_Inner{DstPath: f.Arg(n - 1), Container: c}}},
	}
	for _, source := range f.Args()[:n-1] {
		path, err := absolute(source)
		if err != nil {
			return err
		}
		requests = append(requests, &idb.PushRequest{Value: &idb.PushRequest_Payload{Payload: filePayload(path)}})
	}
	for _, request := range requests {
		if err := stream.Send(request); err != nil {
			// io.EOF means the companion ended the stream. CloseAndRecv
			// reports why.
			if err == io.EOF {
				break
			}
			return fmt.Errorf("push: %w", err)
		}
	}
	if _, err := stream.CloseAndRecv(); err != nil {
		return fmt.Errorf("push: %w", err)
	}
	return nil
}
