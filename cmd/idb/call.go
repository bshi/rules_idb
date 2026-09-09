package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/encoding/prototext"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/dynamicpb"

	"github.com/bshi/rules_idb/idb"
)

// call sends one request to any unary method. It builds the request from
// the proto descriptors rather than the generated client, so every field
// in idb.proto is reachable without a flag for it. run handles it outside
// the command table because it needs the connection, not the typed client.
const (
	callArgs    = "METHOD [REQUEST]"
	callSummary = "send a textproto REQUEST to any unary method and print the JSON response"
)

// service describes the companion's gRPC service.
var service = idb.File_idb_proto.Services().ByName("CompanionService")

// streamingCommands names the command that wraps each streaming method, so
// call can point at it instead of refusing outright.
var streamingCommands = map[string]string{
	"hid":          "tap, multi-tap, swipe, button, key, key-sequence, text, pinch, rotate, shake, or remote",
	"launch":       "launch",
	"install":      "install",
	"add_media":    "add-media",
	"record":       "record",
	"video_stream": "video-stream",
	"log":          "log",
	"tail":         "tail",
	"pull":         "pull",
	"push":         "push",
}

func runCall(ctx context.Context, conn *grpc.ClientConn, args []string) error {
	f := newFlagSet("call", callArgs)
	raw := f.String("raw", "", "print this bytes or string field of the response unencoded, instead of the JSON")
	f.Parse(args)
	if f.NArg() == 0 {
		listMethods(os.Stdout)
		return nil
	}
	if f.NArg() > 2 {
		return fmt.Errorf("call wants METHOD and an optional REQUEST, got %d arguments", f.NArg())
	}
	method, err := lookupMethod(f.Arg(0))
	if err != nil {
		return err
	}
	text := f.Arg(1)
	if text == "-" {
		data, err := io.ReadAll(os.Stdin)
		if err != nil {
			return fmt.Errorf("call: read stdin: %w", err)
		}
		text = string(data)
	}
	request, err := buildRequest(method, text)
	if err != nil {
		return err
	}
	response := dynamicpb.NewMessage(method.Output())
	if err := conn.Invoke(ctx, "/idb.CompanionService/"+string(method.Name()), request, response); err != nil {
		return fmt.Errorf("call %s: %w", method.Name(), err)
	}
	if *raw != "" {
		data, err := rawField(response, *raw)
		if err != nil {
			return err
		}
		_, err = os.Stdout.Write(data)
		return err
	}
	out, err := protojson.MarshalOptions{UseProtoNames: true}.Marshal(response)
	if err != nil {
		return fmt.Errorf("call %s: encode response: %w", method.Name(), err)
	}
	fmt.Println(string(out))
	return nil
}

// lookupMethod finds a unary method by the name idb.proto gives it. A "-"
// stands for "_", so a caller can spell the name like a command.
func lookupMethod(name string) (protoreflect.MethodDescriptor, error) {
	wire := strings.ReplaceAll(name, "-", "_")
	method := service.Methods().ByName(protoreflect.Name(wire))
	if method == nil {
		return nil, fmt.Errorf("call: no method %q; run call with no arguments for the list", name)
	}
	if method.IsStreamingClient() || method.IsStreamingServer() {
		if command, ok := streamingCommands[wire]; ok {
			return nil, fmt.Errorf("call: %s streams; use %s", wire, command)
		}
		return nil, fmt.Errorf("call: %s streams, and call sends only unary requests", wire)
	}
	return method, nil
}

// buildRequest parses textproto into the method's request message. Empty
// text is an empty message.
func buildRequest(method protoreflect.MethodDescriptor, text string) (*dynamicpb.Message, error) {
	request := dynamicpb.NewMessage(method.Input())
	if err := prototext.Unmarshal([]byte(text), request); err != nil {
		return nil, fmt.Errorf("call %s: request: %w", method.Name(), err)
	}
	return request, nil
}

// rawField returns the value of a top-level bytes or string field.
func rawField(m protoreflect.Message, name string) ([]byte, error) {
	field := m.Descriptor().Fields().ByName(protoreflect.Name(name))
	if field == nil {
		return nil, fmt.Errorf("-raw %q: %s has no such field", name, m.Descriptor().Name())
	}
	if field.IsList() || field.IsMap() {
		return nil, fmt.Errorf("-raw %q: a repeated field, want bytes or string", name)
	}
	switch field.Kind() {
	case protoreflect.BytesKind:
		return m.Get(field).Bytes(), nil
	case protoreflect.StringKind:
		return []byte(m.Get(field).String()), nil
	}
	return nil, fmt.Errorf("-raw %q: a %s field, want bytes or string", name, field.Kind())
}

// listMethods prints every unary method with its request and response
// types, which name the messages to read in idb.proto.
func listMethods(w io.Writer) {
	methods := service.Methods()
	width := 0
	for i := 0; i < methods.Len(); i++ {
		if n := len(methods.Get(i).Name()); n > width {
			width = n
		}
	}
	for i := 0; i < methods.Len(); i++ {
		m := methods.Get(i)
		if m.IsStreamingClient() || m.IsStreamingServer() {
			continue
		}
		fmt.Fprintf(w, "%-*s  %s -> %s\n", width, m.Name(), m.Input().Name(), m.Output().Name())
	}
}
