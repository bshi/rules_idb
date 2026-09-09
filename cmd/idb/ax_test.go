package main

import (
	"strings"
	"testing"

	"github.com/bshi/rules_idb/idb"
)

func TestParseTarget(t *testing.T) {
	none, err := parseTarget(nil, "AXLabel", 10, false)
	if err != nil || !none.empty() {
		t.Errorf("parseTarget(nil) = %+v, %v; want an empty target", none, err)
	}
	marker, err := parseTarget([]string{"General"}, "AXLabel", 10, true)
	if err != nil || marker.marker != "General" || marker.depth != 10 || !marker.ignoreCase {
		t.Errorf("parseTarget(General) = %+v, %v; want a case-insensitive marker", marker, err)
	}
	point, err := parseTarget([]string{"10", "20.5"}, "AXLabel", 10, false)
	if err != nil || point.point == nil || point.point.X != 10 || point.point.Y != 20.5 {
		t.Errorf("parseTarget(10 20.5) = %+v, %v; want a point", point, err)
	}
	if _, err := parseTarget([]string{"a", "b", "c"}, "AXLabel", 10, false); err == nil {
		t.Error("parseTarget with three arguments succeeded, want an error")
	}
	if _, err := parseTarget(nil, "nonsense", 10, false); err == nil {
		t.Error("parseTarget with an unknown match key succeeded, want an error")
	}
}

func TestSplitEndpoints(t *testing.T) {
	cases := []struct {
		args        string
		source, dst int
	}{
		{"10 20 30 40", 2, 2},
		{"General Safari", 1, 1},
		{"General 10 20", 1, 2},
		{"10 20 Safari", 2, 1},
		{"10 abc", 1, 1},
	}
	for _, c := range cases {
		source, destination, err := splitEndpoints(strings.Fields(c.args))
		if err != nil || len(source) != c.source || len(destination) != c.dst {
			t.Errorf("splitEndpoints(%q) = %v, %v, %v; want %d and %d tokens", c.args, source, destination, err, c.source, c.dst)
		}
	}
	for _, args := range []string{"", "General", "10 20", "1 2 3 4 5"} {
		if _, _, err := splitEndpoints(strings.Fields(args)); err == nil {
			t.Errorf("splitEndpoints(%q) succeeded, want an error", args)
		}
	}
}

func TestDragRequest(t *testing.T) {
	source, err := parseTarget([]string{"Settings"}, "AXLabel", 10, true)
	if err != nil {
		t.Fatal(err)
	}
	destination, err := target{matchKey: idb.AccessibilityActionRequest_UNIQUE_ID, depth: 5}.parse([]string{"300", "600"})
	if err != nil {
		t.Fatal(err)
	}
	request := dragRequest(source, destination, 1, 2, 3, 4)
	if request.GetMarker() != "Settings" || !request.GetIgnoreCase() || request.GetDepth() != 10 {
		t.Errorf("source = %v; want marker Settings, ignore case, depth 10", request)
	}
	drag := request.GetDrag()
	if drag.GetPoint().GetX() != 300 || drag.GetPoint().GetY() != 600 || drag.GetMarker() != "" {
		t.Errorf("destination = %v; want the point 300 600", drag)
	}
	if drag.GetDestinationMatchKey() != idb.AccessibilityActionRequest_UNIQUE_ID || drag.GetDestinationDepth() != 5 {
		t.Errorf("destination search = %v; want AXUniqueId at depth 5", drag)
	}
	if drag.GetPressDuration() != 1 || drag.GetDuration() != 2 || drag.GetReleaseDuration() != 3 || drag.GetDelta() != 4 {
		t.Errorf("timings = %v; want 1 2 3 4", drag)
	}

	toMarker := dragRequest(destination, source, 0, 0, 0, 0)
	if toMarker.GetPoint().GetX() != 300 || toMarker.GetDrag().GetMarker() != "Settings" {
		t.Errorf("point to marker = %v; want source 300 600 and destination Settings", toMarker)
	}
}
