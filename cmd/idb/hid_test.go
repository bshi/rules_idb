package main

import (
	"testing"

	"github.com/bshi/rules_idb/idb"
)

// describe renders an event sequence as a compact string for comparison.
func describe(events []*idb.HIDEvent) string {
	s := ""
	for _, e := range events {
		switch v := e.Event.(type) {
		case *idb.HIDEvent_Press:
			dir := "down"
			if v.Press.Direction == idb.HIDEvent_UP {
				dir = "up"
			}
			switch a := v.Press.Action.Action.(type) {
			case *idb.HIDEvent_HIDPressAction_Key:
				s += "k" + itoa(int(a.Key.Keycode)) + dir + " "
			case *idb.HIDEvent_HIDPressAction_Touch:
				s += "touch" + dir + " "
			case *idb.HIDEvent_HIDPressAction_Button:
				s += "button" + dir + " "
			}
		case *idb.HIDEvent_Delay:
			s += "delay "
		default:
			s += "other "
		}
	}
	return s
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	digits := ""
	for n > 0 {
		digits = string(rune('0'+n%10)) + digits
		n /= 10
	}
	return digits
}

func TestTyping(t *testing.T) {
	cases := map[string]string{
		"a":   "k4down k4up ",
		"A":   "k225down k4down k4up k225up ",
		"!":   "k225down k30down k30up k225up ",
		"a\n": "k4down k4up k40down k40up ",
	}
	for in, want := range cases {
		events, err := typing(in)
		if err != nil {
			t.Fatalf("typing(%q): %v", in, err)
		}
		if got := describe(events); got != want {
			t.Errorf("typing(%q) = %q, want %q", in, got, want)
		}
	}
	if _, err := typing("é"); err == nil {
		t.Error("typing(\"é\") succeeded, want an error for a character with no usage code")
	}
}

func TestTapDuration(t *testing.T) {
	if got, want := describe(tap(1, 2, 0)), "touchdown touchup "; got != want {
		t.Errorf("tap without duration = %q, want %q", got, want)
	}
	if got, want := describe(tap(1, 2, 0.5)), "touchdown delay touchup "; got != want {
		t.Errorf("tap with duration = %q, want %q", got, want)
	}
}

func TestMultiTap(t *testing.T) {
	got := describe(multiTap(1, 2, 3, 0, 0.1))
	want := "touchdown touchup delay touchdown touchup delay touchdown touchup "
	if got != want {
		t.Errorf("multiTap = %q, want %q", got, want)
	}
}

func TestKeyWithModifiers(t *testing.T) {
	got := describe(keyWithModifiers(4, []uint64{usageLeftControl, usageLeftShift}, 0))
	want := "k224down k225down k4down k4up k225up k224up "
	if got != want {
		t.Errorf("keyWithModifiers = %q, want %q", got, want)
	}
}

func TestParseTarget(t *testing.T) {
	none, err := parseTarget(nil, "AXLabel", 10)
	if err != nil || !none.empty() {
		t.Errorf("parseTarget(nil) = %+v, %v; want an empty target", none, err)
	}
	marker, err := parseTarget([]string{"General"}, "AXLabel", 10)
	if err != nil || marker.marker != "General" || marker.depth != 10 {
		t.Errorf("parseTarget(General) = %+v, %v; want a marker", marker, err)
	}
	point, err := parseTarget([]string{"10", "20.5"}, "AXLabel", 10)
	if err != nil || point.point == nil || point.point.X != 10 || point.point.Y != 20.5 {
		t.Errorf("parseTarget(10 20.5) = %+v, %v; want a point", point, err)
	}
	if _, err := parseTarget([]string{"a", "b", "c"}, "AXLabel", 10); err == nil {
		t.Error("parseTarget with three arguments succeeded, want an error")
	}
	if _, err := parseTarget(nil, "nonsense", 10); err == nil {
		t.Error("parseTarget with an unknown match key succeeded, want an error")
	}
}
