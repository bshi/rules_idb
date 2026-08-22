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

You need an Apple Silicon Mac with macOS 15 or newer and Xcode 26 or newer.
Upstream builds the pinned companion against that toolchain, for arm64 only.

On other operating systems, the binary marks itself incompatible. Bazel skips
it, so `bazel test //...` in your project stays green on all platforms. On an
Intel Mac, the fetch fails with a message that explains the arm64 requirement.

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
| `idb_companion` | v1.5.0.b3, built 2026-08-19 | `extensions.bzl` |
| `idb.proto` | tag v1.5.0.b3, commit 4cad3ae9db9f | `idb/idb.proto` |

**Why we pin a prerelease:** Upstream marks every tag as a prerelease, so
there is no stable release to prefer. The Homebrew formula
`facebook/fb/idb-companion` ships v1.5.0.b3. Upstream builds each release on
a macOS 26 runner with `./build.sh build all`. This is why the binary needs
macOS 15, Xcode 26, and Apple Silicon.

**Updating the companion:** Follow these steps:

1. Set `_VERSION` and `_SHA256` in `extensions.bzl`. Upstream publishes the
   checksum beside the archive as `idb-companion.macos-arm64.tar.gz.sha256`.
2. Re-vendor the proto from the same tag. See "Updating the proto".
3. Run the commands under "Common tasks".
4. Drive a booted simulator with `list`, `describe`, `ax`, and `tap`.

**Updating the proto:** The vendored `idb.proto` is a byte-for-byte copy of
`proto/idb.proto` at the pinned tag. Copy the file from the new tag, then
record its sha256 in `idb/BUILD.bazel`.

**The version trap:** Pin the proto and the binary to the same tag. We use
proto3, so the companion silently ignores any field it does not recognise.
If you pin the proto ahead of the binary, a client can send a field that the
server accepts but ignores. The request then appears to succeed but does
something else.

The `ax` command guards against this. It sets only the `format` field and
leaves filtering to the caller. The pinned binary honours the request's filter
fields (`marker`, `match_key`, `depth`, and `keys`) today. Before you send a
new field, read upstream's history and confirm the field is older than the
pinned companion.

### Common tasks

Run these commands when working on the module:

```
bazel build //...
bazel run //:gazelle
bazel run @rules_go//go -- mod tidy
bazel mod tidy
```

Then drive a booted simulator with `list`, `describe`, `ax`, and `tap`. This
confirms that the pinned companion starts, reports its port, and finds its
`Resources/` directory.

The `go.mod` file exists so Gazelle can resolve imports, not so `go build`
works. Bazel generates the bindings in the `idb/` folder and we never check
them in. The `idb/doc.go` file contains a standalone package clause. This
allows `go mod tidy` to resolve the import locally instead of trying to fetch
the module from GitHub.

### Licence

This project uses the MIT License, in the `LICENSE` file. The vendored proto
keeps its own MIT License from facebook/idb, in `idb/LICENSE`. Do not edit
`idb/idb.proto` by hand.
