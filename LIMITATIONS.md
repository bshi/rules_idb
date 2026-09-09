# Limitations

This document lists what does not work, what works with conditions, and what
the `idb` command leaves out. It has three parts: bugs in the pinned
companion, limits of the `idb` command, and gaps relative to upstream. Each
entry says what you see, why it happens, and what to do instead.

The pinned companion is `idb_companion` v1.5.4. "Upstream" means the
facebook/idb repository at that tag, and its Python `idb` client in
particular.

## Bugs in the pinned companion

These are faults in the companion binary. You cannot fix them from this side
of the gRPC connection. They go away when the pin moves to a companion with
the fix. See "Updating the companion" in `README.md`.

### Seven commands crash the companion

`install`, `add-media`, `push`, `record`, `video-stream`, `tail`, and
`launch -wait` crash the companion. The command prints
`error reading from server: EOF`, and the companion's stderr ends with:

```
NIOThrowingAsyncSequenceProducer allows only a single AsyncIterator to be created
```

Each of these commands sends more than one request frame on one stream.
The companion reads the second frame through a helper named `requiredNext`
(`Companion/Utility/AsyncSequence+Extension.swift`). That helper calls
`first(where:)`, which creates a new iterator on each call. The NIO stream
underneath allows only one iterator, and the second call is a fatal error.

The frames the `idb` command sends match what the upstream Python client
sends, so the upstream client hits the same crash. Upstream's `main` branch
still has the same helper.

What to do instead:

| Command | Alternative |
| --- | --- |
| `install` | `xcrun simctl install UDID PATH` |
| `add-media` | `xcrun simctl addmedia UDID FILE` |
| `record`, `video-stream` | `xcrun simctl io UDID recordVideo FILE` |
| `push` | copy into the container path that `call ls` resolves under `~/Library/Developer/CoreSimulator/Devices/UDID/data` |
| `tail` | `tail -f` on that same host path |
| `launch -wait` | `launch`, then `log` with a predicate for the app |

A `record` or `video-stream` run starts the capture before it crashes, so
an empty or partial output file can remain.

### `video-stream -format mjpeg` fails before it crashes

With `-format mjpeg`, the companion answers `Failed to start Compression
Session -12902` at the start frame, before the crash above. `-12902` is
VideoToolbox's parameter error. The other formats reach the crash.

### `call focus` fails when the terminal is not frontmost

`call focus` asks macOS to activate the Simulator app. macOS refuses when the
caller is not the frontmost process, and the companion reports
`Failed to focus <NSRunningApplication ...>`. This is a macOS rule, not a
bug in the `idb` command. Click the Simulator window yourself, or run the
command from a terminal that is frontmost.

## Limits of the `idb` command

These come from how the `idb` command is built. They hold for every
companion version.

### Only Apple Silicon Macs

The pinned companion is built for arm64 only and needs macOS 15 and Xcode
26. On an Intel Mac, the fetch fails with a message that says so. On Linux
and Windows, the binary marks itself incompatible and Bazel skips it. The
last universal companion release, v1.1.8, is from 2022 and predates Xcode
26.

### Flags go before positional arguments

Go's flag parser stops at the first argument that does not start with `-`.
`swipe -duration 0.3 200 600 200 200` works.
`swipe 200 600 200 200 -duration 0.3` fails with "wants 4 arguments, got
6". The same rule applies to the global flags, which go before the command
name.

### One companion per command

Every command except `list` starts a companion, drives it, and kills it.
Start-up takes about two seconds. A script that sends a hundred taps pays
that cost a hundred times. The companion's `--idle-shutdown-time` and a
shared server would avoid it, but the `idb` command does not offer that mode.

The `idb` command kills the companion with SIGKILL rather than asking it to shut
down. The companion cleans its temporary directory only on a normal exit,
so files can accumulate under its temporary directory.

### Streams end on the deadline

`log`, `record`, `video-stream`, `tail`, and `launch -wait` run until the
`-timeout` deadline passes or you press Ctrl-C. The default deadline is 60
seconds. A deadline that passes counts as a normal end for these commands,
not an error, so a script cannot tell a 60-second capture from one that was
cut short.

After the stop message, the `idb` command waits up to 30 seconds for the
companion to finish. A recording that takes longer to close reports "the
companion did not end the stream within 30s of stop".

### A marker search right after `launch` can miss

`launch` returns as soon as the app's process starts. An `ax MARKER` or
`tap MARKER` sent at once can run before the app draws its first screen and
report "found no element whose AXLabel contains ...". Wait a moment, or
poll `ax` until the element appears.

### `text` types only the US keyboard

`text` maps each character to a USB HID usage code from the US keyboard
layout. It types ASCII letters, digits, punctuation, space, tab, and
newline. Any other character, including accented letters and emoji, fails
with "no HID usage code for it". Paste such text through `set-value` on the
text field instead.

The simulator interprets usage codes through its own keyboard layout. With
a non-US layout selected in the simulator, the characters that appear can
differ from the ones you typed.

### `call` sends unary requests only

`call` refuses a method that takes or returns a stream, and names the
command that wraps it. A streaming method needs more than one request
frame, or a reader that runs until Ctrl-C, and `call` offers neither. The
streaming methods with no command (`debugserver`, `dap`, `repl`,
`instruments_run`, `xctrace_record`, `xctest_run`, `connect`) stay out of
reach.

### `pull` writes into a directory

`pull SOURCE DIRECTORY` copies the file into DIRECTORY under its own name,
and creates DIRECTORY if it is missing. You cannot rename the file on the
way out. `pull tmp/a.txt out.txt` produces `out.txt/a.txt`.

### No test starts a companion

The unit tests in `cmd/idb` check the event sequences the touch and
keyboard commands build, the target and drag request builders, and `call`'s
method lookup and request parsing. Nothing in `bazel test //...` starts a
companion or drives a simulator. A change to `dial`, to a request shape, or
to the pin shows up only when you drive a booted simulator by hand.

### No `-h` for the global flags from a command

`idb tap -h` prints the `tap` flags. `idb -h` prints the global flags and
the command list. There is no single page that prints both.

## Gaps relative to upstream

These are upstream features the `idb` command does not offer.

### Sessions that outlive a command

The `idb` command does not wrap `debugserver`, `dap`, `repl`, `instruments`,
`xctrace_record`, or `connect`. Each opens a session that must stay alive
across many client calls, and the `idb` command kills the companion when the
command ends.

### Fields the commands do not send

- `install` sends a host path only. It does not stream file data, fetch a
  URL, choose a compression format, set a name hint, or link a dSYM to a
  bundle.
- `pull` always asks the companion to copy the file on the host. It does not
  stream a tar back, which only a remote companion needs.
- `record` always writes to a host path. It does not stream the video back.
  It also sends none of the encode options (`fps`, `scale_factor`,
  `avg_bitrate`, `key_frame_rate`) that arrived in v1.5.4, because the
  command crashes the pinned companion and nothing could verify them.

`call` sends whatever the request holds, so no unary method has a gap.

### Upstream commands with no named command here

These upstream commands have no named command here: `crash-delete`,
`clear-keychain`, `contacts-update`, `contacts-clear`, `photos-clear`,
`set-locale`, `xctest-list-tests`, and `xctest-run`. All but `xctest-run`
are unary, so `call` reaches them (`call crash_delete`, `call
clear_keychain`, and so on). Nothing on the development host has run them
against a simulator and confirmed the result. `xctest-run` streams and
stays out of reach.

`xcrun simctl` covers some of the same ground: `simctl privacy` for
permissions, `simctl keychain` for the keychain, and `xcodebuild test` for
test bundles.

### Commands upstream groups differently

Upstream nests interaction commands under `idb ui` and file commands under
`idb file`. The `idb` command uses flat names: `tap` rather than `ui tap`,
`pull` rather than `file pull`. Upstream's `ui describe-all`,
`ui describe-point`, and `ui describe` are one command here, `ax`, which
takes no target, a point, or a marker. Upstream's `ui drag-and-drop` is
`drag`. Upstream's other verbs, such as `describe`, `list-apps`, and
`file ls`, are `call` requests here; see the table in `README.md`.

### Simulator lifecycle

The `idb` command does not boot, shut down, erase, create, clone, or delete
simulators. The companion offers `--boot`, `--shutdown`, `--erase`,
`--create`, `--clone`, and `--delete`, and `xcrun simctl` offers the same.
Use `simctl`.

### Physical devices

Pass `-only ""` to let the companion see devices. Nobody has run the `idb`
command against a device. The `remote` command targets tvOS. It has only run
against an iPhone simulator, where it succeeds and nobody checked the effect.
