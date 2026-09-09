# rules_idb

`rules_idb` is a Bazel module that automates the iOS simulator. It lets you
tap, swipe, type, read the accessibility tree, launch apps, and take
screenshots. You can use this to test changes to an iOS app in a real
simulator without a person at the keyboard.

`xcrun simctl` installs, launches, and screenshots a simulator, but it cannot
touch the screen.

The other way to send a touch is AppleScript keystroke injection. That approach
has three problems. It needs the macOS Accessibility permission. It attaches
that permission to whatever process owns the terminal. And it hangs instead of
failing when the permission is missing.

This module talks to the simulator through `idb_companion` instead. It needs no
permission at all.

Two names recur in this document. "The companion" is `idb_companion`, the
server that drives the simulator. "Upstream" is facebook/idb, the project
that publishes the companion.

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

You do not need to configure anything else. The module declares the fetch
for the companion itself, so Bazel downloads the pinned binary for you.

### Usage

Run the `idb` command through Bazel to control a simulator:

```
bazel run @rules_idb//:idb -- [flags] COMMAND [command flags] [arguments]
```

Run it with no arguments to print every command. Every command accepts `-h`
and prints its own flags. Put flags before positional arguments: the Go flag
parser stops at the first argument that does not start with `-`, so
`swipe -duration 0.3 200 600 200 200` works and
`swipe 200 600 200 200 -duration 0.3` fails. The same holds for
`drag -duration 1 100 300 300 300` and `call -raw image_data screenshot`.

The global flags go before the command name:

- `-udid`: Which simulator to drive. The default, `booted`, picks the single
  booted simulator and fails if none or several are booted. `only` picks the
  single simulator of any state, which fails on a Mac with more than one
  simulator installed. `list` prints the UDID of every simulator on the host.
- `-timeout`: The deadline for the whole command. The default is 60 seconds.
  Streaming commands run until it passes.
- `-log-level`: How much the companion logs to stderr, `info` or `debug`.
- `-only`: Which target kinds the companion considers. The default,
  `simulator`, skips the device frameworks and the five-second wait for a
  device to appear.

The most common commands:

```
bazel run @rules_idb//:idb -- list
bazel run @rules_idb//:idb -- launch com.apple.Preferences
bazel run @rules_idb//:idb -- ax
bazel run @rules_idb//:idb -- tap General
bazel run @rules_idb//:idb -- tap 201 406
bazel run @rules_idb//:idb -- swipe 200 600 200 200
bazel run @rules_idb//:idb -- text alice@example.test
bazel run @rules_idb//:idb -- key 40
bazel run @rules_idb//:idb -- button home
bazel run @rules_idb//:idb -- call describe
bazel run @rules_idb//:idb -- call -raw image_data screenshot > out.png
```

The named commands fall into five groups. `call` reaches everything else.

**Touch and keyboard.** `tap`, `multi-tap`, `swipe`, `button`, `key`,
`key-sequence`, `text`, `pinch`, `rotate`, `shake`, and `remote`.

- `tap`: Takes a point or a marker. With a point, it sends a touch;
  `-duration` holds the touch for a long press. With a marker, it asks the
  accessibility API to find the element whose label contains the marker,
  scroll it into view, and press it. `-ignore-case` matches the marker
  regardless of case. `-expected-value` refuses to tap unless the element's
  value matches.
- `key`: Takes a USB HID (human interface device) usage code. For example,
  `40` is the Return key. `-shift`, `-control`, `-option`, `-command`, and
  `-tab` hold a modifier around the press.
- `text`: Types a string. It automatically holds the shift key for characters
  that need it.
- `button`: Presses `home`, `lock`, `siri`, `side-button`, or `apple-pay`.

**Accessibility.** `ax`, `scroll`, `set-value`, and `drag`. See "Finding
elements on screen" below.

**Apps.** `launch`, `install`, and `add-media`.

- `launch`: Fails if the app is already running, unless you pass
  `-foreground-if-running`. With `-wait`, it streams the app's output until
  the deadline or Ctrl-C, then terminates the app.

**Streams.** `log`, `record`, `video-stream`, and `tail`. These run until the
`-timeout` deadline passes or you press Ctrl-C. Set `-timeout` to the length
you want.

**Files on the target.** `pull` and `push`. Each takes `-container` and
`-bundle-id`. The default container is `root`, the simulator's whole file
system, or `application` when you pass `-bundle-id`. `pull` takes a host
directory as its destination and keeps the file's name.

### Any other method: `call`

`call METHOD [REQUEST]` sends one request to a method in `idb/idb.proto`,
waits for its one response, and prints that response as JSON. It works for
every method that does not stream. The named commands above exist because
they do work a single request cannot express: they build touch sequences,
run streams, or find elements by marker. Everything else is a plain
request, and `call` sends it.

- `METHOD` is the name the proto gives the method, such as `describe` or
  `accessibility_info`. You may write `-` for `_`. Run `call` with no
  arguments to list the methods with their request and response types.
- `REQUEST` is the request message in textproto syntax. Spell enum values
  the way the proto does, such as `format: JPEG`. Omit it for an empty
  request, or pass `-` to read it from stdin.
- `-raw FIELD` prints one bytes or string field of the response unencoded,
  instead of the JSON. This is how you save a screenshot. Put `-raw` before
  `METHOD`.

```
bazel run @rules_idb//:idb -- call describe
bazel run @rules_idb//:idb -- call uninstall 'bundle_id: "com.example.app"'
bazel run @rules_idb//:idb -- call approve 'bundle_id: "com.example.app" permissions: [PHOTOS, CAMERA]'
bazel run @rules_idb//:idb -- call ls 'paths: "/" container { kind: ROOT }'
bazel run @rules_idb//:idb -- call -raw image_data screenshot 'format: JPEG compression_quality: 0.5' > out.jpg
```

The JSON is the companion's whole response, so `call describe` shows every
field the companion reports, and `call screenshot` without `-raw` shows the
image's format and dimensions beside the base64 image data. If you name a
streaming method, `call` refuses and tells you which command wraps it.

Earlier versions had a named command for each of these methods:

| Old command | Now |
| --- | --- |
| `describe` | `call describe` |
| `screenshot FILE` | `call -raw image_data screenshot > FILE` |
| `focus` | `call focus` |
| `open-url URL` | `call open_url 'url: "URL"'` |
| `terminate ID` | `call terminate 'bundle_id: "ID"'` |
| `list-apps` | `call list_apps` |
| `uninstall ID` | `call uninstall 'bundle_id: "ID"'` |
| `approve ID photos` | `call approve 'bundle_id: "ID" permissions: [PHOTOS]'` |
| `revoke ID photos` | `call revoke 'bundle_id: "ID" permissions: [PHOTOS]'` |
| `set-location LAT LON` | `call set_location 'location { latitude: LAT longitude: LON }'` |
| `notification ID JSON` | `call send_notification 'bundle_id: "ID" json_payload: "JSON"'` |
| `memory-warning` | `call simulate_memory_warning` |
| `set-preference NAME VALUE` | `call setting 'string_setting { setting: ANY name: "NAME" value: "VALUE" value_type: "string" }'` |
| `get-preference NAME` | `call get_setting 'setting: ANY name: "NAME"'` |
| `list-locales` | `call list_settings 'setting: LOCALE'` |
| `hardware-keyboard on` | `call setting 'hardware_keyboard { enabled: true }'` |
| `ls PATH` | `call ls 'paths: "PATH" container { kind: ROOT }'` |
| `mkdir PATH` | `call mkdir 'path: "PATH" container { kind: ROOT }'` |
| `mv A B` | `call mv 'src_paths: "A" dst_path: "B" container { kind: ROOT }'` |
| `rm PATH` | `call rm 'paths: "PATH" container { kind: ROOT }'` |
| `crash-list` | `call crash_list` |
| `crash-show NAME` | `call -raw contents crash_show 'name: "NAME"'` |
| `xctest-list` | `call xctest_list_bundles` |

### Finding elements on screen

To make your test scripts survive layout changes, do not hardcode tap
coordinates. Instead, find controls by name.

The simplest way is `tap MARKER`. The companion finds the element whose
`AXLabel` contains the marker, scrolls it into view, and presses it. Pass
`-match-key AXUniqueId` to match the accessibility identifier instead,
`-depth` to search deeper than ten levels, and `-ignore-case` to match
regardless of case.

To read the tree yourself, use `ax`. With no arguments, it prints the whole
screen. Every element carries a `frame`, which gives its position and size,
and a `children` list, which nests the tree. With a marker, it prints only
the matching element. With `X Y`, it prints the element at that point.

Example output for `ax General` in the Settings app:

```json
{"elements":{"AXLabel":"General","AXUniqueId":"com.apple.settings.general","type":"Button",
  "frame":{"x":16,"y":380.33,"width":370,"height":52},"children":[]}}
```

To tap the element from its frame instead, tap its centre: `tap 201 406`.

Three flags change what `ax` prints. `-format complete` wraps the tree in a
document that also names the backend that served it, the screen bounds,
whether the tree was truncated, and any modal that blocks the app. `-key`
limits each element to the keys you name. `-api` chooses the backend.

To list every element whose label contains a string, or only the elements a
user can act on, send the request through `call`, which reaches the fields
`ax` has no flags for:

```
bazel run @rules_idb//:idb -- call accessibility_info 'format: NESTED match: "settings" ignore_case: true filter: FILTER_INTERACTABLE'
```

`scroll` and `set-value` take the same targets as `tap`: a point, a marker,
or, for `scroll`, nothing, which means the frontmost app.

`drag SOURCE DESTINATION` presses the source, moves to the destination, and
releases. Each is a point or a marker: `drag 100 300 300 300`,
`drag Photo Album`, or `drag Photo 300 600`. `-to-match-key` and `-to-depth`
address the destination marker when it needs different settings from the
source. `-press-duration`, `-duration`, `-release-duration`, and `-delta`
shape the gesture; each defaults to the companion's own value.

The `idb` command prints the JSON exactly as the companion returns it. You can
parse it with `jq` or with the script that drives your test.

**Note on units:** The `tap`, `swipe`, `drag`, and `ax` commands use
**points**, and `call describe` reports the screen in both. Screenshots use
pixels, which are three times larger than points on these devices. A
screenshot request can take `unit: POINTS` so that its `crop` uses the same
numbers as `tap`.

### Known limits

`LIMITATIONS.md` lists what does not work and why. The short version: the
pinned companion crashes on `install`, `add-media`, `push`, `record`,
`video-stream`, `tail`, and `launch -wait`, and the `idb` command does not
wrap the companion's debugger, REPL, and profiler sessions.

## For maintainers

This section explains how the module works for people who maintain it.

### Module layout

- **`extensions.bzl`**: Fetches the pinned `idb_companion` binary and explains
  the pin.
- **`cmd/idb`**: The command-line tool. `main.go` starts and stops the
  companion and dispatches commands. `hid.go`, `ax.go`, `app.go`,
  `stream.go`, and `files.go` each hold one command group. `call.go` sends
  a textproto request to any unary method. The `_test.go` files check the
  event sequences, the target and request builders, and the method lookup.
- **`idb`**: The vendored protobuf contract and the generated Go bindings.
- **`LIMITATIONS.md`**: Bugs in the pinned companion, limits of the `idb`
  command, and gaps relative to upstream.

### Architecture

The companion is a gRPC server. For every command except `list`, the `idb`
command does four things:

1. Starts an `idb_companion` process for the target simulator.
2. Reads the port number from the first line of JSON that the companion prints.
3. Speaks to the companion using its gRPC API.
4. Stops the companion.

Nothing stays running between commands. `list` is the exception: the companion
answers it directly and exits, so no server starts.

Streaming commands add a step. They open their stream on a context that the
deadline does not cancel, wait for the deadline or Ctrl-C, send the stream's
stop message, and wait up to 30 seconds for the companion to finish. A
recording needs that time to close its file. Ctrl-C ends the command context,
so the first press stops cleanly and a second press kills the process.

The client uses standard `grpc-go`. The bindings come from `rules_go`'s
standard `go_grpc_library`. This module does not define a protoc compiler and
does not pin a plugin.

**Why the port is 0:** The `idb` command asks the companion for port 0, not
the companion's default of 10882. With a fixed port, two commands run one
after another would race: the second binds before the first has released the
port, and fails with `EADDRINUSE`. With port 0, the operating system assigns
a free port, and the companion reports which port it received.

**Why the companion gets `--only simulator`:** Without it, the companion also
loads the device frameworks and waits up to five seconds for a device to
appear before it resolves `booted` or `only`. Pass `-only ""` to drive a
physical device.

### Versions and pinning

The companion binary and the protobuf definition have separate pins. Both
must come from the same upstream tag.

| Component | Version | Location |
| --- | --- | --- |
| `idb_companion` | v1.5.4, built 2026-09-08 | `extensions.bzl` |
| `idb.proto` | tag v1.5.4, commit 1679bf546199 | `idb/idb.proto` |

**Why this version:** Upstream stopped marking tags as prereleases at
v1.5.1, so v1.5.4 is a stable release. The Homebrew formula
`facebook/fb/idb-companion` also ships v1.5.4. Upstream builds each release on
a macOS 26 runner with `./build.sh build all`. This is why the binary needs
macOS 15, Xcode 26, and Apple Silicon.

**Updating the companion:** Follow these steps:

1. Set `_VERSION` and `_SHA256` in `extensions.bzl`. Upstream publishes the
   checksum beside the archive as `idb-companion.macos-arm64.tar.gz.sha256`.
2. Re-vendor the proto from the same tag. See "Updating the proto".
3. Run the commands under "Common tasks".
4. Drive a booted simulator with `list`, `call describe`, `ax`, and `tap`.
5. Try `record` and `push`. If they stop crashing the companion, remove the
   entry in `LIMITATIONS.md` and the notes in the command summaries.

**Updating the proto:** The vendored `idb.proto` is a byte-for-byte copy of
`proto/idb.proto` at the pinned tag. Copy the file from the new tag, then
record its sha256 in `idb/BUILD.bazel`.

**The version trap:** Pin the proto and the binary to the same tag. The
proto is proto3, so the companion silently ignores any field it does not
recognise.
If you pin the proto ahead of the binary, a client can send a field that the
server accepts but ignores. The request then appears to succeed but does
something else.

`call` can send any field in the vendored proto, so the proto must never be
newer than the binary. With both at one tag, every field `call` can express
is one the companion honours.

**The command set:** A named command exists only where a single request
cannot do the job: the touch and keyboard commands build event sequences,
the stream commands start, drain, and stop, and the accessibility commands
find elements by point or marker. Everything unary goes through `call`.
Before you add a named command, ask whether `call` already covers it. When
you do add one, read the companion's method handler first. Handlers that
read more than one request frame crash the pinned companion; see
`LIMITATIONS.md`.

### Common tasks

Run these commands when working on the module:

```
bazel build //...
bazel test //...
bazel run //:gazelle
bazel run @rules_go//go -- mod tidy
bazel mod tidy
```

Then drive a booted simulator with `list`, `call describe`, `ax`, and `tap`.
This confirms that the pinned companion starts, reports its port, and finds
its `Resources/` directory.

The `go.mod` file exists so Gazelle can resolve imports, not so `go build`
works. Bazel generates the bindings in the `idb/` folder, and the repository
does not hold them. The `idb/doc.go` file contains a standalone package
clause. This allows `go mod tidy` to resolve the import locally instead of
trying to fetch the module from GitHub.

### Licence

This project uses the MIT License, in the `LICENSE` file. The vendored proto
keeps its own MIT License from facebook/idb, in `idb/LICENSE`. Do not edit
`idb/idb.proto` by hand.
