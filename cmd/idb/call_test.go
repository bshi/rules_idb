package main

import (
	"bytes"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/bshi/rules_idb/idb"
)

func TestLookupMethod(t *testing.T) {
	for _, name := range []string{"screenshot", "accessibility_info", "accessibility-info"} {
		method, err := lookupMethod(name)
		if err != nil {
			t.Errorf("lookupMethod(%q): %v", name, err)
		} else if !strings.HasSuffix(string(method.Input().Name()), "Request") {
			t.Errorf("lookupMethod(%q) takes %s, want a request type", name, method.Input().Name())
		}
	}
	if _, err := lookupMethod("nonsense"); err == nil {
		t.Error("lookupMethod(nonsense) succeeded, want an error")
	}
	streams := map[string]string{"hid": "tap", "record": "record", "log": "log", "xctest_run": "unary"}
	for name, want := range streams {
		_, err := lookupMethod(name)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("lookupMethod(%q) = %v; want an error naming %q", name, err, want)
		}
	}
}

func TestBuildRequest(t *testing.T) {
	method, err := lookupMethod("screenshot")
	if err != nil {
		t.Fatal(err)
	}
	got, err := buildRequest(method, `format: JPEG compression_quality: 0.5 crop { width: 200 height: 200 } unit: POINTS`)
	if err != nil {
		t.Fatal(err)
	}
	want := &idb.ScreenshotRequest{
		Format:             idb.ScreenshotRequest_JPEG,
		CompressionQuality: 0.5,
		Crop:               &idb.ScreenshotRequest_Rect{Width: 200, Height: 200},
		Unit:               idb.ScreenshotRequest_POINTS,
	}
	if !bytes.Equal(marshal(t, got), marshal(t, want)) {
		t.Errorf("buildRequest = %v, want %v", got, want)
	}

	empty, err := buildRequest(method, "")
	if err != nil || len(marshal(t, empty)) != 0 {
		t.Errorf("buildRequest(\"\") = %v, %v; want an empty message", empty, err)
	}
	if _, err := buildRequest(method, "nonsense: 1"); err == nil {
		t.Error("buildRequest with an unknown field succeeded, want an error")
	}
}

func marshal(t *testing.T, m proto.Message) []byte {
	t.Helper()
	data, err := proto.MarshalOptions{Deterministic: true}.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestRawField(t *testing.T) {
	response := (&idb.ScreenshotResponse{ImageData: []byte("png bytes"), ImageFormat: "png"}).ProtoReflect()
	if got, err := rawField(response, "image_data"); err != nil || string(got) != "png bytes" {
		t.Errorf("rawField(image_data) = %q, %v", got, err)
	}
	if got, err := rawField(response, "image_format"); err != nil || string(got) != "png" {
		t.Errorf("rawField(image_format) = %q, %v", got, err)
	}
	for _, name := range []string{"destination", "screen_scale", "nope"} {
		if _, err := rawField(response, name); err == nil {
			t.Errorf("rawField(%s) succeeded, want an error", name)
		}
	}
}
