# rules_idb

`rules_idb` is a Bazel module that automates the iOS simulator. It lets you
tap, type, and read the accessibility tree. You can use this to test changes to
an iOS app in a real simulator without a person at the keyboard.

`xcrun simctl` installs, launches, and screenshots a simulator, but it cannot
touch the screen.

The other way to send a touch is AppleScript keystroke injection. That approach
has three problems. It needs the macOS Accessibility permission. It attaches
that permission to whatever process owns the terminal. And it hangs instead of
failing when the permission is missing.

This module talks to the simulator through `idb_companion` instead. It needs no
permission at all.

## For users

This section explains how to install and use the module in your own Bazel
project.

### Requirements

You must run this on macOS with Xcode installed. On other operating systems,
the binary marks itself incompatible. Bazel will skip it, which ensures that
running `bazel test //...` in your project stays green on all platforms.

### Installation

Add the module to your `MODULE.bazel` file:

```python
bazel_dep(name = "rules_idb", version = "0.1.0")

git_override(
    module_name = "rules_idb",
    remote = "https://github.com/bshi/rules_idb.git",
    commit = "…",
)
```

You do not need to wire anything else. The module declares the fetch for
`idb_companion` itself, so the pinned binary arrives automatically through the
dependency graph.

### Usage

Run the `idb` command through Bazel to control a simulator. `UDID` is the
simulator's unique device identifier, which `list` prints for every simulator
on the host. Here are the available commands:

```
bazel run @rules_idb//:idb -- list
bazel run @rules_idb//:idb -- -udid UDID describe
bazel run @rules_idb//:idb -- -udid UDID ax
bazel run @rules_idb//:idb -- -udid UDID tap 201 402
bazel run @rules_idb//:idb -- -udid UDID text alice@example.test
bazel run @rules_idb//:idb -- -udid UDID key 40
```

- `key`: Takes a USB HID (human interface device) usage code. For example,
  `40` is the Return key.
- `text`: Types a string. It automatically holds the shift key for characters
  that need it.

### Finding elements on screen

To make your test scripts survive layout changes, do not hardcode tap
coordinates. Instead, use the `ax` command to find controls by name.

The `ax` command prints the companion's accessibility JSON. This is the whole
accessibility tree. Every element carries a `frame`, which gives its position
and size, and a `children` list, which nests the tree.

Example output:

```json
[{"AXLabel":"Settings","type":"Application","frame":{"x":0,"y":0,"width":402,"height":874},
  "children":[{"AXLabel":"General","type":"Button",
               "frame":{"x":16,"y":380.33,"width":370,"height":52},"children":[]}]}]
```

Instead of tapping a measured coordinate, your test taps the centre of the
control's frame. To tap the "General" button in this example, you tap its
centre: `tap 201 406`.

The `idb` command prints the JSON exactly as the companion returns it. You can
parse it with `jq` or with the script that drives your test.

**Note on units:** The `tap`, `ax`, and `describe` commands use **points**.
Screenshots use pixels, which are three times larger than points on these
devices.

## For maintainers

This section explains how the module works for people who maintain it.

### Module layout

- **`extensions.bzl`**: Fetches the pinned `idb_companion` binary and explains
  the pin.
- **`cmd/idb`**: The command-line tool. It starts, drives, and stops the
  companion.
- **`idb`**: The vendored protobuf contract and the generated Go bindings.

### Architecture

`idb_companion`, which this document calls the companion, is a gRPC server.
For every command except `list`, the `idb` command does four things:

1. Starts an `idb_companion` process for the target simulator.
2. Reads the port number from the first line of JSON that the companion prints.
3. Speaks to the companion using its gRPC API.
4. Stops the companion.

Nothing stays running between commands. `list` is the exception: the companion
answers it directly and exits, so no server starts.

The client uses standard `grpc-go`. The bindings come from `rules_go`'s
standard `go_grpc_library`. This module does not define a protoc compiler and
does not pin a plugin.

**Why we use port 0:** We tell the companion to use port 0, not its default
port of 10882. If we used a fixed port, two commands run one after another
would race. The second command binds before the first has released the port,
and fails with `EADDRINUSE`. By using port 0, the operating system assigns a
free port, and the companion reports which port it received.

### Versions and pinning

We pin the companion binary and the protobuf definition separately. They do not
match.

| Component | Version | Location |
| --- | --- | --- |
| `idb_companion` | v1.1.8, built Aug 2022 | `extensions.bzl` |
| `idb.proto` | main, commit bb719ac9f3c8 | `idb/idb.proto` |

**Why the companion is old:** Version 1.1.8 is the last release where the
upstream project built a binary. While the project is active, you must build
newer versions from source against a full Xcode installation. Because the
binary loads Xcode's private frameworks, its age is a genuine risk. However, we
verified v1.1.8 against Xcode 26: it correctly lists simulators, reports screen
geometry, and drives taps and typing.

**Updating the proto:** The vendored `idb.proto` is the upstream file after
running `buf format`. This formatter rewraps long streaming `rpc` lines but
changes nothing else. To refresh the file, copy the new revision and run the
formatter. Do not try to compare bytes directly against the upstream file.

**The version trap:** Using a newer proto than the server creates a trap.
Because we use proto3, the companion silently ignores any fields it does not
recognise. If you send a request using a field added after 2022, the companion
accepts the request but ignores the new field.

For example, `AccessibilityInfo` has new fields (`marker`, `match_key`,
`depth`, and `keys`) that postdate our pinned binary. If you try to use them,
the filter silently does nothing. Because of this, the `ax` command only sets
the `format` field and leaves filtering to the caller. Always check a new
field's age before you send it.

### Common tasks

Run these commands when working on the module:

```
bazel build //...
bazel run //:gazelle
bazel run @rules_go//go -- mod tidy
bazel mod tidy
```

The `go.mod` file exists so Gazelle can resolve imports, not so `go build`
works. Bazel generates the bindings in the `idb/` folder and we never check
them in. The `idb/doc.go` file contains a standalone package clause. This
allows `go mod tidy` to resolve the import locally instead of trying to fetch
the module from GitHub.

### Licence

This project uses the MIT License, in the `LICENSE` file. The vendored proto
keeps its own MIT License from facebook/idb, in `idb/LICENSE`. Do not edit
`idb/idb.proto` by hand.
