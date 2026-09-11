package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strconv"

	"github.com/bshi/rules_idb/idb"
)

// hidCommands inject touches, buttons, keys, and motion through the
// companion's hid stream. Coordinates are in points.
var hidCommands = []command{
	{"tap", "X Y | MARKER", "tap a point, or the element whose label matches MARKER", runTap},
	{"multi-tap", "X Y", "tap a point several times (default: double tap)", runMultiTap},
	{"swipe", "X1 Y1 X2 Y2", "drag from one point to another", runSwipe},
	{"button", "NAME", "press home, lock, siri, side-button, or apple-pay", runButton},
	{"key", "CODE", "press a USB HID usage code, with optional modifiers", runKey},
	{"key-sequence", "CODE...", "press several usage codes in order", runKeySequence},
	{"text", "STRING", "type a string; shift is held for characters that need it", runText},
	{"pinch", "X Y SCALE", "pinch around a point; SCALE above 1 zooms in", runPinch},
	{"rotate", "ORIENTATION", "rotate to portrait, portrait-upside-down, landscape-left, or landscape-right", runRotate},
	{"shake", "", "shake the device", runShake},
	{"remote", "ACTION", "send a Siri Remote action: up, down, left, right, select, or menu", runRemote},
}

func runTap(ctx context.Context, client idb.CompanionServiceClient, args []string) error {
	f := newFlagSet("tap", "X Y | MARKER")
	duration := f.Float64("duration", 0, "seconds to hold the touch; 0 taps at once")
	api := f.String("api", "hid", "how to tap a point: hid sends a touch, ax presses the accessibility element there")
	parseTargetArgs := targetFlags(f)
	expectedValue := f.String("expected-value", "", "tap only if the element's -expected-key equals this value (implies -api ax)")
	expectedKey := f.String("expected-key", "AXLabel", "accessibility key -expected-value checks")
	f.Parse(args)

	if *api != "hid" && *api != "ax" {
		return fmt.Errorf("-api %q: want hid or ax", *api)
	}
	target, err := parseTargetArgs(f.Args())
	if err != nil {
		return err
	}
	if target.empty() {
		return fmt.Errorf("tap wants X Y or a MARKER")
	}
	if target.marker == "" && target.ignoreCase {
		return fmt.Errorf("-ignore-case applies only to a MARKER")
	}
	useAX := target.marker != "" || *api == "ax" || *expectedValue != ""
	if !useAX {
		return send(ctx, client, tap(target.point.GetX(), target.point.GetY(), *duration))
	}
	if *duration != 0 {
		return fmt.Errorf("-duration applies only to a touch, not an accessibility press")
	}
	if target.marker != "" && isFlagSet(f, "api") && *api == "hid" {
		return fmt.Errorf("a MARKER always taps through the accessibility API; drop -api hid")
	}
	return axTap(ctx, client, target, *expectedValue, *expectedKey)
}

func runMultiTap(ctx context.Context, client idb.CompanionServiceClient, args []string) error {
	f := newFlagSet("multi-tap", "X Y")
	count := f.Int("count", 2, "number of taps")
	duration := f.Float64("duration", 0, "seconds to hold each touch")
	pause := f.Float64("pause", 0.1, "seconds between taps")
	f.Parse(args)
	if err := wantArgs(f, 2); err != nil {
		return err
	}
	point, err := parsePoint(f.Arg(0), f.Arg(1))
	if err != nil {
		return err
	}
	if *count < 1 {
		return fmt.Errorf("-count %d: want at least 1", *count)
	}
	return send(ctx, client, multiTap(point.X, point.Y, *count, *duration, *pause))
}

func runSwipe(ctx context.Context, client idb.CompanionServiceClient, args []string) error {
	f := newFlagSet("swipe", "X1 Y1 X2 Y2")
	duration := f.Float64("duration", 0, "seconds the drag takes; 0 uses the companion's default")
	delta := f.Float64("delta", 0, "points between touch samples along the line; 0 uses the companion's default")
	f.Parse(args)
	if err := wantArgs(f, 4); err != nil {
		return err
	}
	start, err := parsePoint(f.Arg(0), f.Arg(1))
	if err != nil {
		return err
	}
	end, err := parsePoint(f.Arg(2), f.Arg(3))
	if err != nil {
		return err
	}
	return send(ctx, client, []*idb.HIDEvent{swipe(start, end, *delta, *duration)})
}

func runButton(ctx context.Context, client idb.CompanionServiceClient, args []string) error {
	f := newFlagSet("button", "NAME")
	duration := f.Float64("duration", 0, "seconds to hold the button")
	f.Parse(args)
	if err := wantArgs(f, 1); err != nil {
		return err
	}
	v, err := enumValue("button", f.Arg(0), idb.HIDEvent_HIDButtonType_value)
	if err != nil {
		return err
	}
	return send(ctx, client, pressFor(buttonAction(idb.HIDEvent_HIDButtonType(v)), *duration))
}

func runKey(ctx context.Context, client idb.CompanionServiceClient, args []string) error {
	f := newFlagSet("key", "CODE")
	duration := f.Float64("duration", 0, "seconds to hold the key")
	shift := f.Bool("shift", false, "hold Shift")
	control := f.Bool("control", false, "hold Control")
	option := f.Bool("option", false, "hold Option")
	cmdKey := f.Bool("command", false, "hold Command")
	tab := f.Bool("tab", false, "hold Tab, for iOS Full Keyboard Access")
	f.Parse(args)
	if err := wantArgs(f, 1); err != nil {
		return err
	}
	code, err := parseUsage(f.Arg(0))
	if err != nil {
		return err
	}
	// Modifiers go down in this order and come up in reverse. The order
	// matches the upstream client.
	var modifiers []uint64
	for _, m := range []struct {
		on   bool
		code uint64
	}{{*control, usageLeftControl}, {*option, usageLeftOption}, {*shift, usageLeftShift}, {*cmdKey, usageLeftCommand}, {*tab, usageTab}} {
		if m.on {
			modifiers = append(modifiers, m.code)
		}
	}
	return send(ctx, client, keyWithModifiers(code, modifiers, *duration))
}

func runKeySequence(ctx context.Context, client idb.CompanionServiceClient, args []string) error {
	f := newFlagSet("key-sequence", "CODE...")
	f.Parse(args)
	if err := wantAtLeast(f, 1); err != nil {
		return err
	}
	var events []*idb.HIDEvent
	for _, arg := range f.Args() {
		code, err := parseUsage(arg)
		if err != nil {
			return err
		}
		events = append(events, press(keyAction(code))...)
	}
	return send(ctx, client, events)
}

func runText(ctx context.Context, client idb.CompanionServiceClient, args []string) error {
	f := newFlagSet("text", "STRING")
	f.Parse(args)
	if err := wantArgs(f, 1); err != nil {
		return err
	}
	events, err := typing(f.Arg(0))
	if err != nil {
		return err
	}
	return send(ctx, client, events)
}

func runPinch(ctx context.Context, client idb.CompanionServiceClient, args []string) error {
	f := newFlagSet("pinch", "X Y SCALE")
	duration := f.Float64("duration", 0.5, "seconds the gesture takes")
	radius := f.Float64("radius", 100, "starting distance of each finger from the centre, in points")
	f.Parse(args)
	if err := wantArgs(f, 3); err != nil {
		return err
	}
	center, err := parsePoint(f.Arg(0), f.Arg(1))
	if err != nil {
		return err
	}
	scale, err := parseFloat("scale", f.Arg(2))
	if err != nil {
		return err
	}
	return send(ctx, client, []*idb.HIDEvent{pinch(center, scale, *duration, *radius)})
}

func runRotate(ctx context.Context, client idb.CompanionServiceClient, args []string) error {
	f := newFlagSet("rotate", "ORIENTATION")
	f.Parse(args)
	if err := wantArgs(f, 1); err != nil {
		return err
	}
	v, err := enumValue("rotate", f.Arg(0), idb.HIDEvent_HIDOrientationType_value)
	if err != nil {
		return err
	}
	return send(ctx, client, []*idb.HIDEvent{orientation(idb.HIDEvent_HIDOrientationType(v))})
}

func runShake(ctx context.Context, client idb.CompanionServiceClient, args []string) error {
	f := newFlagSet("shake", "")
	f.Parse(args)
	if err := wantArgs(f, 0); err != nil {
		return err
	}
	return send(ctx, client, []*idb.HIDEvent{shake()})
}

// remoteUsages maps a Siri Remote action onto the keyboard usage the tvOS
// focus engine reads for it. Arrows move focus, Return selects, and Escape
// acts as Menu.
var remoteUsages = map[string]uint64{
	"up": 0x52, "down": 0x51, "left": 0x50, "right": 0x4F, "select": 0x28, "menu": 0x29,
}

func runRemote(ctx context.Context, client idb.CompanionServiceClient, args []string) error {
	f := newFlagSet("remote", "ACTION")
	duration := f.Float64("duration", 0, "seconds to hold the action")
	f.Parse(args)
	if err := wantArgs(f, 1); err != nil {
		return err
	}
	code, ok := remoteUsages[f.Arg(0)]
	if !ok {
		return fmt.Errorf("remote %q: want up, down, left, right, select, or menu", f.Arg(0))
	}
	return send(ctx, client, pressFor(keyAction(code), *duration))
}

func parseUsage(s string) (uint64, error) {
	code, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("key %q: want a USB HID usage code: %w", s, err)
	}
	return code, nil
}

// isFlagSet reports whether the caller passed the named flag, as opposed to
// the flag holding its default.
func isFlagSet(f *flag.FlagSet, name string) bool {
	set := false
	f.Visit(func(fl *flag.Flag) {
		if fl.Name == name {
			set = true
		}
	})
	return set
}

// send writes the events to the companion's hid stream and waits for its
// reply. The companion plays the events in order.
func send(ctx context.Context, client idb.CompanionServiceClient, events []*idb.HIDEvent) error {
	stream, err := client.Hid(ctx)
	if err != nil {
		return fmt.Errorf("hid: %w", err)
	}
	for _, event := range events {
		if err := stream.Send(event); err != nil {
			// io.EOF means the companion ended the stream. CloseAndRecv
			// reports why.
			if err == io.EOF {
				break
			}
			return fmt.Errorf("send hid event: %w", err)
		}
	}
	if _, err := stream.CloseAndRecv(); err != nil {
		return fmt.Errorf("hid: %w", err)
	}
	return nil
}

// Event construction. These functions mirror idb/common/hid.py upstream.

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

func buttonAction(button idb.HIDEvent_HIDButtonType) *idb.HIDEvent_HIDPressAction {
	return &idb.HIDEvent_HIDPressAction{
		Action: &idb.HIDEvent_HIDPressAction_Button{
			Button: &idb.HIDEvent_HIDButton{Button: button},
		},
	}
}

func pressEvent(action *idb.HIDEvent_HIDPressAction, direction idb.HIDEvent_HIDDirection) *idb.HIDEvent {
	return &idb.HIDEvent{Event: &idb.HIDEvent_Press{
		Press: &idb.HIDEvent_HIDPress{Action: action, Direction: direction},
	}}
}

func delay(seconds float64) *idb.HIDEvent {
	return &idb.HIDEvent{Event: &idb.HIDEvent_Delay{
		Delay: &idb.HIDEvent_HIDDelay{Duration: seconds},
	}}
}

// press returns the down and up events for a single action.
func press(action *idb.HIDEvent_HIDPressAction) []*idb.HIDEvent {
	return pressFor(action, 0)
}

// pressFor returns the down and up events for an action, with a delay of
// the given seconds between them. A zero duration adds no delay.
func pressFor(action *idb.HIDEvent_HIDPressAction, seconds float64) []*idb.HIDEvent {
	events := []*idb.HIDEvent{pressEvent(action, idb.HIDEvent_DOWN)}
	if seconds > 0 {
		events = append(events, delay(seconds))
	}
	return append(events, pressEvent(action, idb.HIDEvent_UP))
}

func tap(x, y, seconds float64) []*idb.HIDEvent {
	return pressFor(touchAction(x, y), seconds)
}

func multiTap(x, y float64, count int, seconds, pause float64) []*idb.HIDEvent {
	var events []*idb.HIDEvent
	for i := 0; i < count; i++ {
		if i > 0 {
			events = append(events, delay(pause))
		}
		events = append(events, tap(x, y, seconds)...)
	}
	return events
}

// keyWithModifiers holds each modifier down, presses the key, and releases
// the modifiers in reverse order.
func keyWithModifiers(code uint64, modifiers []uint64, seconds float64) []*idb.HIDEvent {
	var events []*idb.HIDEvent
	for _, m := range modifiers {
		events = append(events, pressEvent(keyAction(m), idb.HIDEvent_DOWN))
	}
	events = append(events, pressFor(keyAction(code), seconds)...)
	for i := len(modifiers) - 1; i >= 0; i-- {
		events = append(events, pressEvent(keyAction(modifiers[i]), idb.HIDEvent_UP))
	}
	return events
}

func swipe(start, end *idb.Point, delta, seconds float64) *idb.HIDEvent {
	return &idb.HIDEvent{Event: &idb.HIDEvent_Swipe{
		Swipe: &idb.HIDEvent_HIDSwipe{Start: start, End: end, Delta: delta, Duration: seconds},
	}}
}

func pinch(center *idb.Point, scale, seconds, radius float64) *idb.HIDEvent {
	return &idb.HIDEvent{Event: &idb.HIDEvent_Pinch{
		Pinch: &idb.HIDEvent_HIDPinch{Center: center, Scale: scale, Duration: seconds, Radius: radius},
	}}
}

func orientation(o idb.HIDEvent_HIDOrientationType) *idb.HIDEvent {
	return &idb.HIDEvent{Event: &idb.HIDEvent_Orientation{
		Orientation: &idb.HIDEvent_HIDOrientation{Orientation: o},
	}}
}

func shake() *idb.HIDEvent {
	return &idb.HIDEvent{Event: &idb.HIDEvent_Shake{Shake: &idb.HIDEvent_HIDShake{}}}
}

// typing returns the key events that type s.
func typing(s string) ([]*idb.HIDEvent, error) {
	var events []*idb.HIDEvent
	for _, r := range s {
		code, shifted, ok := usage(r)
		if !ok {
			return nil, fmt.Errorf("cannot type %q: no HID usage code for it", r)
		}
		if !shifted {
			events = append(events, press(keyAction(code))...)
			continue
		}
		// Shift stays held around the character key. Sent as its own
		// keystroke, it reaches the simulator as an action separate from
		// the letter.
		events = append(events, keyWithModifiers(code, []uint64{usageLeftShift}, 0)...)
	}
	return events, nil
}

// Modifier usage codes from the USB HID keyboard page.
const (
	usageTab         = 43
	usageLeftControl = 224
	usageLeftShift   = 225
	usageLeftOption  = 226
	usageLeftCommand = 227
)

// unshifted maps a character to its USB HID keyboard usage code.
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
