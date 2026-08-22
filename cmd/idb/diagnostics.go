package main

import (
	"context"
	"flag"
	"fmt"
	"time"

	"github.com/bshi/rules_idb/idb"
)

// diagnosticCommands read crash logs and list XCTest bundles.
var diagnosticCommands = []command{
	{"crash-list", "", "list crash logs, newest first", runCrashList},
	{"crash-show", "NAME", "print one crash log", runCrashShow},
	{"xctest-list", "", "list installed test bundles", runXctestList},
}

// crashQueryFlags adds the flags that narrow a crash log query.
func crashQueryFlags(f *flag.FlagSet) func() *idb.CrashLogQuery {
	bundleID := f.String("bundle-id", "", "only crashes of this app")
	name := f.String("name", "", "only the crash log with this name")
	since := f.Uint64("since", 0, "only crashes at or after this Unix time")
	before := f.Uint64("before", 0, "only crashes before this Unix time")
	return func() *idb.CrashLogQuery {
		return &idb.CrashLogQuery{BundleId: *bundleID, Name: *name, Since: *since, Before: *before}
	}
}

func printCrashes(list []*idb.CrashLogInfo) {
	for _, c := range list {
		when := time.Unix(int64(c.GetTimestamp()), 0).UTC().Format(time.RFC3339)
		fmt.Printf("%s\t%s\t%s\t%d\t%s\n", when, c.GetName(), c.GetProcessName(), c.GetProcessIdentifier(), c.GetBundleId())
	}
}

func runCrashList(ctx context.Context, client idb.CompanionServiceClient, args []string) error {
	f := newFlagSet("crash-list", "")
	query := crashQueryFlags(f)
	f.Parse(args)
	if err := wantArgs(f, 0); err != nil {
		return err
	}
	response, err := client.CrashList(ctx, query())
	if err != nil {
		return fmt.Errorf("crash-list: %w", err)
	}
	printCrashes(response.GetList())
	return nil
}

func runCrashShow(ctx context.Context, client idb.CompanionServiceClient, args []string) error {
	f := newFlagSet("crash-show", "NAME")
	f.Parse(args)
	if err := wantArgs(f, 1); err != nil {
		return err
	}
	response, err := client.CrashShow(ctx, &idb.CrashShowRequest{Name: f.Arg(0)})
	if err != nil {
		return fmt.Errorf("crash-show: %w", err)
	}
	fmt.Print(response.GetContents())
	return nil
}

func runXctestList(ctx context.Context, client idb.CompanionServiceClient, args []string) error {
	f := newFlagSet("xctest-list", "")
	f.Parse(args)
	if err := wantArgs(f, 0); err != nil {
		return err
	}
	response, err := client.XctestListBundles(ctx, &idb.XctestListBundlesRequest{})
	if err != nil {
		return fmt.Errorf("xctest-list: %w", err)
	}
	for _, b := range response.GetBundles() {
		fmt.Printf("%s\t%s\t%s\n", b.GetBundleId(), b.GetName(), joinArchitectures(b.GetArchitectures()))
	}
	return nil
}
