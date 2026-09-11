package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/bshi/rules_idb/idb"
)

// streamCommands keep a stream open until the deadline passes or the user
// presses Ctrl-C. Those that write a file then send a stop message, wait
// for the companion to finish the file, and exit.
var streamCommands = []command{
	{"log", "[PREDICATE...]", "stream the target's system log; -companion streams the companion's own log", runLog},
	{"record", "FILE", "record the screen to an MP4 file (crashes the pinned companion; see LIMITATIONS.md)", runRecord},
	{"video-stream", "FILE", "stream encoded video frames to a file (crashes the pinned companion; see LIMITATIONS.md)", runVideoStream},
	{"tail", "PATH", "stream appends to a file on the target (crashes the pinned companion; see LIMITATIONS.md)", runTail},
}

// stopGrace bounds the wait after a stop message. The companion finishes
// writing a recording before it ends the stream, which takes seconds, not
// minutes.
const stopGrace = 30 * time.Second

// untilStopped waits for ctx to end, asks the companion to stop, and then
// waits for the stream to drain. done reports the drain's result. When the
// companion ends the stream on its own first, untilStopped returns that
// result and sends no stop. A stop that reports io.EOF means the companion
// ended the stream in the meantime, and done carries the reason.
func untilStopped(ctx context.Context, done <-chan error, stop func() error) error {
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}
	if err := stop(); err != nil && err != io.EOF {
		return fmt.Errorf("stop: %w", err)
	}
	select {
	case err := <-done:
		return err
	case <-time.After(stopGrace):
		return fmt.Errorf("the companion did not end the stream within %s of stop", stopGrace)
	}
}

// drain copies each message's bytes to w until the stream ends. It returns
// nil on a clean end.
func drain(recv func() ([]byte, error), w io.Writer) <-chan error {
	done := make(chan error, 1)
	go func() {
		for {
			data, err := recv()
			if err == io.EOF {
				done <- nil
				return
			}
			if err != nil {
				done <- err
				return
			}
			if len(data) > 0 {
				w.Write(data)
			}
		}
	}()
	return done
}

// detached returns a context the command deadline does not cancel. Stream
// commands use it so the companion is still reachable for the stop message
// after ctx ends.
func detached() (context.Context, context.CancelFunc) {
	return context.WithCancel(context.Background())
}

func runLog(ctx context.Context, client idb.CompanionServiceClient, args []string) error {
	f := newFlagSet("log", "[PREDICATE...]")
	companion := f.Bool("companion", false, "stream the companion's log instead of the target's")
	f.Parse(args)
	source := idb.LogRequest_TARGET
	if *companion {
		source = idb.LogRequest_COMPANION
	}
	// This stream has no stop message. Ending ctx cancels it, and that
	// cancellation is the normal way the command ends.
	stream, err := client.Log(ctx, &idb.LogRequest{Arguments: f.Args(), Source: source})
	if err != nil {
		return fmt.Errorf("log: %w", err)
	}
	err = <-drain(func() ([]byte, error) {
		response, err := stream.Recv()
		return response.GetOutput(), err
	}, os.Stdout)
	if err != nil && ctx.Err() != nil {
		return nil
	}
	return describeError("log", err)
}

func runRecord(ctx context.Context, client idb.CompanionServiceClient, args []string) error {
	f := newFlagSet("record", "FILE")
	f.Parse(args)
	if err := wantArgs(f, 1); err != nil {
		return err
	}
	path, err := absolute(f.Arg(0))
	if err != nil {
		return err
	}
	streamCtx, cancel := detached()
	defer cancel()
	stream, err := client.Record(streamCtx)
	if err != nil {
		return fmt.Errorf("record: %w", err)
	}
	start := &idb.RecordRequest{Control: &idb.RecordRequest_Start_{Start: &idb.RecordRequest_Start{FilePath: path}}}
	if err := stream.Send(start); err != nil {
		return fmt.Errorf("record: %w", err)
	}
	done := drain(func() ([]byte, error) {
		response, err := stream.Recv()
		return response.GetLogOutput(), err
	}, os.Stderr)
	return describeError("record", untilStopped(ctx, done, func() error {
		if err := stream.Send(&idb.RecordRequest{Control: &idb.RecordRequest_Stop_{Stop: &idb.RecordRequest_Stop{}}}); err != nil {
			return err
		}
		return stream.CloseSend()
	}))
}

func runVideoStream(ctx context.Context, client idb.CompanionServiceClient, args []string) error {
	f := newFlagSet("video-stream", "FILE")
	fps := f.Uint64("fps", 0, "frames per second; 0 uses the companion's default")
	format := f.String("format", "h264", "h264, rbga, mjpeg, minicap, or i420")
	quality := f.Float64("quality", 1, "compression quality from 0 to 1")
	scale := f.Float64("scale", 1, "scale factor applied to the frames")
	bitrate := f.Float64("bitrate", 0, "average bitrate; 0 uses the companion's default")
	keyFrameRate := f.Float64("key-frame-rate", 0, "key frame rate; 0 uses the companion's default")
	f.Parse(args)
	if err := wantArgs(f, 1); err != nil {
		return err
	}
	v, err := enumValue("-format", *format, idb.VideoStreamRequest_Format_value)
	if err != nil {
		return err
	}
	path, err := absolute(f.Arg(0))
	if err != nil {
		return err
	}
	streamCtx, cancel := detached()
	defer cancel()
	stream, err := client.VideoStream(streamCtx)
	if err != nil {
		return fmt.Errorf("video-stream: %w", err)
	}
	start := &idb.VideoStreamRequest{Control: &idb.VideoStreamRequest_Start_{Start: &idb.VideoStreamRequest_Start{
		FilePath:           path,
		Fps:                *fps,
		Format:             idb.VideoStreamRequest_Format(v),
		CompressionQuality: *quality,
		ScaleFactor:        *scale,
		AvgBitrate:         *bitrate,
		KeyFrameRate:       *keyFrameRate,
	}}}
	if err := stream.Send(start); err != nil {
		return fmt.Errorf("video-stream: %w", err)
	}
	done := drain(func() ([]byte, error) {
		response, err := stream.Recv()
		return response.GetLogOutput(), err
	}, os.Stderr)
	return describeError("video-stream", untilStopped(ctx, done, func() error {
		if err := stream.Send(&idb.VideoStreamRequest{Control: &idb.VideoStreamRequest_Stop_{Stop: &idb.VideoStreamRequest_Stop{}}}); err != nil {
			return err
		}
		return stream.CloseSend()
	}))
}

func runTail(ctx context.Context, client idb.CompanionServiceClient, args []string) error {
	f := newFlagSet("tail", "PATH")
	container := containerFlags(f)
	f.Parse(args)
	if err := wantArgs(f, 1); err != nil {
		return err
	}
	c, err := container()
	if err != nil {
		return err
	}
	streamCtx, cancel := detached()
	defer cancel()
	stream, err := client.Tail(streamCtx)
	if err != nil {
		return fmt.Errorf("tail: %w", err)
	}
	start := &idb.TailRequest{Control: &idb.TailRequest_Start_{Start: &idb.TailRequest_Start{Container: c, Path: f.Arg(0)}}}
	if err := stream.Send(start); err != nil {
		return fmt.Errorf("tail: %w", err)
	}
	done := drain(func() ([]byte, error) {
		response, err := stream.Recv()
		return response.GetData(), err
	}, os.Stdout)
	return describeError("tail", untilStopped(ctx, done, func() error {
		if err := stream.Send(&idb.TailRequest{Control: &idb.TailRequest_Stop_{Stop: &idb.TailRequest_Stop{}}}); err != nil {
			return err
		}
		return stream.CloseSend()
	}))
}
