package main

import (
	"context"
	"flag"
	"fmt"
	"strconv"

	"github.com/bshi/rules_idb/idb"
)

// axCommands read and drive the accessibility tree. They address elements
// by point or by marker, so a test need not hardcode coordinates.
var axCommands = []command{
	{"ax", "[X Y | MARKER]", "print the accessibility tree as JSON, or one element by point or marker", runAX},
	{"scroll", "DIRECTION [X Y | MARKER]", "scroll an element up, down, left, right, or visible (into view)", runScroll},
	{"set-value", "VALUE (X Y | MARKER)", "set an element's accessibility value", runSetValue},
	{"drag", "SOURCE DESTINATION", "press an element or point, drag it to another, and release; each is X Y or a MARKER", runDrag},
}

// target is what an accessibility request addresses: a point, an element
// found by a marker, or nothing, which means the whole screen or the
// frontmost app.
type target struct {
	point      *idb.Point
	marker     string
	matchKey   idb.AccessibilityActionRequest_SearchableKey
	depth      uint32
	ignoreCase bool
}

func (t target) empty() bool { return t.point == nil && t.marker == "" }

// parse reads positional arguments the way the upstream client does: two
// numbers are a point, one token is a marker, and none is no target. The
// match key, depth, and case rule come from t. Quote a marker that looks
// like a coordinate pair.
func (t target) parse(args []string) (target, error) {
	switch len(args) {
	case 0:
		return t, nil
	case 1:
		t.marker = args[0]
		return t, nil
	case 2:
		if isNumber(args[0]) {
			if point, err := parsePoint(args[0], args[1]); err == nil {
				t.point = point
				return t, nil
			}
		}
	}
	return target{}, fmt.Errorf("want X Y coordinates or a single MARKER, got %d arguments", len(args))
}

func parseTarget(args []string, matchKey string, depth uint, ignoreCase bool) (target, error) {
	key, err := searchableKey(matchKey)
	if err != nil {
		return target{}, err
	}
	return target{matchKey: key, depth: uint32(depth), ignoreCase: ignoreCase}.parse(args)
}

func isNumber(s string) bool {
	_, err := strconv.ParseFloat(s, 64)
	return err == nil
}

// targetFlags adds -match-key, -depth, and -ignore-case to f. The returned
// function parses the positional target after f.Parse.
func targetFlags(f *flag.FlagSet) func(args []string) (target, error) {
	matchKey := f.String("match-key", "AXLabel", "accessibility key a MARKER matches against")
	depth := f.Uint("depth", 10, "deepest tree level a MARKER search visits")
	ignoreCase := f.Bool("ignore-case", false, "match a MARKER regardless of case")
	return func(args []string) (target, error) {
		return parseTarget(args, *matchKey, *depth, *ignoreCase)
	}
}

// searchableKeys spells the proto's SearchableKey values the way the
// upstream client does.
var searchableKeys = map[string]idb.AccessibilityActionRequest_SearchableKey{
	"AXLabel":          idb.AccessibilityActionRequest_LABEL,
	"AXUniqueId":       idb.AccessibilityActionRequest_UNIQUE_ID,
	"AXValue":          idb.AccessibilityActionRequest_VALUE,
	"title":            idb.AccessibilityActionRequest_TITLE,
	"role":             idb.AccessibilityActionRequest_ROLE,
	"role_description": idb.AccessibilityActionRequest_ROLE_DESCRIPTION,
	"subrole":          idb.AccessibilityActionRequest_SUBROLE,
	"help":             idb.AccessibilityActionRequest_HELP,
	"placeholder":      idb.AccessibilityActionRequest_PLACEHOLDER,
}

func searchableKey(name string) (idb.AccessibilityActionRequest_SearchableKey, error) {
	if key, ok := searchableKeys[name]; ok {
		return key, nil
	}
	names := make([]string, 0, len(searchableKeys))
	for n := range searchableKeys {
		names = append(names, n)
	}
	return 0, fmt.Errorf("match key %q: want one of %v", name, sorted(names))
}

var axFormats = map[string]idb.AccessibilityInfoRequest_Format{
	"default":  idb.AccessibilityInfoRequest_LEGACY,
	"nested":   idb.AccessibilityInfoRequest_NESTED,
	"complete": idb.AccessibilityInfoRequest_COMPLETE,
}

// runAX prints the accessibility JSON the companion returns. The request's
// match and filter fields have no flags here; send them through call.
func runAX(ctx context.Context, client idb.CompanionServiceClient, args []string) error {
	f := newFlagSet("ax", "[X Y | MARKER]")
	format := f.String("format", "nested", "default (a flat array), nested (children inside parents), or complete (the tree plus which backend served it, screen bounds, truncation, and any blocking modal)")
	parseTargetArgs := targetFlags(f)
	var keys stringList
	f.Var(&keys, "key", "accessibility key to include; repeat for several, omit for the default set")
	api := f.String("api", "", "backend that serves the read: ax, axbridge, or axbridge-persistent; empty uses the companion's default")
	profile := f.Bool("profile", false, "collect element counts and timings (reported by -format complete only)")
	coverage := f.Bool("frame-coverage", false, "collect upper-region frame coverage (reported by -format complete only)")
	f.Parse(args)

	wire, ok := axFormats[*format]
	if !ok {
		return fmt.Errorf("-format %q: want default, nested, or complete", *format)
	}
	t, err := parseTargetArgs(f.Args())
	if err != nil {
		return err
	}
	request := &idb.AccessibilityInfoRequest{
		Format:               wire,
		Keys:                 keys,
		Profile:              *profile,
		CollectFrameCoverage: *coverage,
	}
	if *api != "" {
		v, err := enumValue("-api", *api, idb.AccessibilityInfoRequest_Backend_value)
		if err != nil {
			return err
		}
		request.Backend = idb.AccessibilityInfoRequest_Backend(v)
	}
	if t.marker != "" {
		request.Marker = t.marker
		request.MatchKey = t.matchKey
		request.Depth = t.depth
		request.IgnoreCase = t.ignoreCase
	} else if t.point != nil {
		request.Point = t.point
	}
	response, err := client.AccessibilityInfo(ctx, request)
	if err != nil {
		return fmt.Errorf("accessibility info: %w", err)
	}
	fmt.Println(response.GetJson())
	return nil
}

func runScroll(ctx context.Context, client idb.CompanionServiceClient, args []string) error {
	f := newFlagSet("scroll", "DIRECTION [X Y | MARKER]")
	parseTargetArgs := targetFlags(f)
	f.Parse(args)
	if err := wantAtLeast(f, 1); err != nil {
		return err
	}
	v, err := enumValue("scroll", f.Arg(0), idb.AccessibilityActionRequest_Scroll_Direction_value)
	if err != nil {
		return err
	}
	t, err := parseTargetArgs(f.Args()[1:])
	if err != nil {
		return err
	}
	request := actionRequest(t)
	request.Action = &idb.AccessibilityActionRequest_Scroll_{
		Scroll: &idb.AccessibilityActionRequest_Scroll{Direction: idb.AccessibilityActionRequest_Scroll_Direction(v)},
	}
	return axAction(ctx, client, "scroll", request)
}

func runSetValue(ctx context.Context, client idb.CompanionServiceClient, args []string) error {
	f := newFlagSet("set-value", "VALUE (X Y | MARKER)")
	parseTargetArgs := targetFlags(f)
	f.Parse(args)
	if err := wantAtLeast(f, 2); err != nil {
		return err
	}
	t, err := parseTargetArgs(f.Args()[1:])
	if err != nil {
		return err
	}
	request := actionRequest(t)
	request.Action = &idb.AccessibilityActionRequest_SetValue_{
		SetValue: &idb.AccessibilityActionRequest_SetValue{Value: f.Arg(0)},
	}
	return axAction(ctx, client, "set-value", request)
}

func runDrag(ctx context.Context, client idb.CompanionServiceClient, args []string) error {
	f := newFlagSet("drag", "SOURCE DESTINATION")
	parseSource := targetFlags(f)
	toMatchKey := f.String("to-match-key", "", "accessibility key the DESTINATION marker matches against; empty uses -match-key")
	toDepth := f.Uint("to-depth", 0, "deepest tree level the DESTINATION search visits; 0 uses -depth")
	press := f.Float64("press-duration", 0, "seconds to hold the source before moving; 0 uses the companion's default of 0.5")
	duration := f.Float64("duration", 0, "seconds the move takes; 0 uses the companion's default of 0.5")
	release := f.Float64("release-duration", 0, "seconds to hold at the destination before releasing; 0 uses the companion's default of 0.1")
	delta := f.Float64("delta", 0, "points between touch samples along the way; 0 uses the companion's default of 10")
	f.Parse(args)

	sourceArgs, destinationArgs, err := splitEndpoints(f.Args())
	if err != nil {
		return err
	}
	source, err := parseSource(sourceArgs)
	if err != nil {
		return err
	}
	destination := target{matchKey: source.matchKey, depth: source.depth, ignoreCase: source.ignoreCase}
	if *toMatchKey != "" {
		if destination.matchKey, err = searchableKey(*toMatchKey); err != nil {
			return err
		}
	}
	if *toDepth != 0 {
		destination.depth = uint32(*toDepth)
	}
	if destination, err = destination.parse(destinationArgs); err != nil {
		return err
	}
	return axAction(ctx, client, "drag", dragRequest(source, destination, *press, *duration, *release, *delta))
}

// splitEndpoints divides two to four positional arguments into a source
// and a destination. Two leading numbers are a point; otherwise the first
// token is a marker. The destination gets the rest.
func splitEndpoints(args []string) (source, destination []string, err error) {
	n := 1
	if len(args) >= 2 && isNumber(args[0]) && isNumber(args[1]) {
		n = 2
	}
	if rest := len(args) - n; len(args) < 2 || rest < 1 || rest > 2 {
		return nil, nil, fmt.Errorf("drag wants SOURCE DESTINATION, each X Y or a MARKER, got %d arguments", len(args))
	}
	return args[:n], args[n:], nil
}

// dragRequest addresses source and carries destination and the timings in
// the drag action. A zero timing means the companion's default.
func dragRequest(source, destination target, press, duration, release, delta float64) *idb.AccessibilityActionRequest {
	drag := &idb.AccessibilityActionRequest_Drag{
		DestinationMatchKey: destination.matchKey,
		DestinationDepth:    destination.depth,
		PressDuration:       press,
		Duration:            duration,
		ReleaseDuration:     release,
		Delta:               delta,
	}
	if destination.marker != "" {
		drag.Destination = &idb.AccessibilityActionRequest_Drag_Marker{Marker: destination.marker}
	} else {
		drag.Destination = &idb.AccessibilityActionRequest_Drag_Point{Point: destination.point}
	}
	request := actionRequest(source)
	request.Action = &idb.AccessibilityActionRequest_Drag_{Drag: drag}
	return request
}

// axTap presses an element through the accessibility API. The companion
// finds the element, scrolls it into view if needed, and performs its
// press action.
func axTap(ctx context.Context, client idb.CompanionServiceClient, t target, expectedValue, expectedKey string) error {
	key, err := searchableKey(expectedKey)
	if err != nil {
		return err
	}
	request := actionRequest(t)
	request.Action = &idb.AccessibilityActionRequest_Tap_{
		Tap: &idb.AccessibilityActionRequest_Tap{
			CheckExpectedValue: expectedValue != "",
			ExpectedValue:      expectedValue,
			ExpectedKey:        key,
		},
	}
	return axAction(ctx, client, "tap", request)
}

// actionRequest returns a request addressed at t. An empty target addresses
// the frontmost application element.
func actionRequest(t target) *idb.AccessibilityActionRequest {
	request := &idb.AccessibilityActionRequest{MatchKey: t.matchKey, Depth: t.depth, IgnoreCase: t.ignoreCase}
	if t.marker != "" {
		request.Target = &idb.AccessibilityActionRequest_Marker{Marker: t.marker}
	} else if t.point != nil {
		request.Target = &idb.AccessibilityActionRequest_Point{Point: t.point}
	}
	return request
}

func axAction(ctx context.Context, client idb.CompanionServiceClient, name string, request *idb.AccessibilityActionRequest) error {
	if _, err := client.AccessibilityAction(ctx, request); err != nil {
		return fmt.Errorf("accessibility %s: %w", name, err)
	}
	return nil
}
