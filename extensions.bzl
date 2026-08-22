"""Hermetic fetch of idb_companion, the simulator automation server.

This extension downloads the pinned release and exposes it as
`@idb_companion//:companion`, which //cmd/idb spawns. This avoids a system
install and a Homebrew tap. The checksum ensures the fetch is reproducible.

The archive and checksum match `brew install facebook/fb/idb-companion`, so
fetching it here loses nothing.

Note three details about the pinned binary:

**It is a prerelease, and it runs only on Apple Silicon.** Upstream marks
every tag as a prerelease, so there is no stable release to prefer. The
Homebrew formula ships v1.5.0.b3, and so does this extension. Upstream builds
each release on a macOS 26 runner, for arm64 only. As a result, the binary
needs macOS 15 or newer, Xcode 26 or newer, and an Apple Silicon host. The
extension fails on an Intel Mac. The last universal release, v1.1.8, is from
2022 and predates Xcode 26.

**The whole archive must stay together.** The archive has no top-level
directory. The companion executable sits at the root, beside `idb-repl`, the
SwiftPM resource bundles, and a `Resources/` directory. `Resources/` holds
the shim dylibs, SimulatorFrameworkBridge, and ReplHost.app. The companion
finds `Resources/` next to its own executable after it resolves symlinks.
This is why Bazel's runfiles symlink works: it resolves into this repository,
where `Resources/` is a real directory. A target that takes only the
executable produces a companion that crashes on startup.

**No codesign step runs here.** Upstream's release workflow signs the
executables, the shim dylibs, and the bundles with an ad-hoc signature. Bazel
extracts the archive exactly as shipped, so the signatures remain valid. A
`codesign` call would needlessly require the host toolchain in the path.

To update the pin, set `_VERSION` and `_SHA256`. Upstream publishes the
checksum beside the archive as `idb-companion.macos-arm64.tar.gz.sha256`.
"""

_VERSION = "1.5.0.b3"

# Upstream builds arm64 only, so there is one archive and no per-platform
# table. Only Apple Silicon Macs can run this binary.
_SHA256 = "d282ad759b6a21a86a5b5a111c5f1ef33f47ec65e533558c7ef293ccab8194c7"

_BUILD = """\
# The whole archive. The companion finds Resources/ next to its own
# executable and loads the SwiftPM bundles from the same place, so every
# file must be present. A target that takes only idb_companion produces a
# binary that cannot start.
filegroup(
    name = "companion",
    srcs = glob(
        ["**"],
        exclude = ["BUILD.bazel"],
        allow_empty = False,
    ),
    visibility = ["//visibility:public"],
)
"""

def _idb_companion_repo_impl(rctx):
    if not rctx.os.name.lower().startswith("mac"):
        # This is not a failure. //cmd/idb marks itself incompatible on
        # non-macOS systems, but the fetch step must still complete analysis.
        rctx.file("BUILD.bazel", 'filegroup(name = "companion", visibility = ["//visibility:public"])\n')
        return

    if rctx.os.arch not in ("aarch64", "arm64"):
        fail(
            "idb_companion v{v} runs only on arm64, but this host is {arch}. ".format(v = _VERSION, arch = rctx.os.arch) +
            "Upstream builds every v1.5.0 release for arm64 only. " +
            "The last universal release, v1.1.8 from 2022, predates Xcode 26. " +
            "rules_idb therefore supports only Apple Silicon Macs.",
        )

    rctx.download_and_extract(
        url = "https://github.com/facebook/idb/releases/download/v{v}/idb-companion.macos-arm64.tar.gz".format(v = _VERSION),
        sha256 = _SHA256,
    )
    rctx.file("BUILD.bazel", _BUILD)

_idb_companion_repo = repository_rule(implementation = _idb_companion_repo_impl)

def _idb_companion_ext_impl(_mctx):
    _idb_companion_repo(name = "idb_companion")

idb_companion = module_extension(implementation = _idb_companion_ext_impl)
