"""Hermetic fetch of idb_companion, the simulator automation server.

This extension downloads the pinned release and exposes it as
`@idb_companion//:companion`, which //cmd/idb spawns. This avoids a system
install and a Homebrew tap. The checksum ensures the fetch is reproducible.

The archive and checksum match `brew install facebook/fb/idb-companion`, so
fetching it here loses nothing.

Note two details about the pinned binary:

**v1.1.8 is four years old and is still the current binary.** It is the last
upstream release that includes a built artifact. The project remains active,
but you must build from source against a full Xcode to get a newer version.
The binary loads Xcode's private frameworks, making its age a practical risk.
Therefore, we verify the pin rather than assuming it works:
`bazel run @rules_idb//:idb -- list` successfully enumerates the host's
simulators, and `describe` reports the screen geometry. We confirmed both
commands against Xcode 26.

**No codesign step runs here.** The Homebrew formula re-signs the dSYM shims
after installation because it moves them into the Cellar. Bazel extracts the
archive exactly as shipped. The binary finds its frameworks using the
`@executable_path/../Frameworks` rpath, so the original signatures remain
valid. Adding a `codesign` call would unnecessarily require the host
toolchain in the path.
"""

_VERSION = "1.1.8"

# We use one universal (arm64 + x86_64) archive, so we do not need a
# per-platform table. Only macOS hosts can run this binary.
_SHA256 = "3b72cc6a9a5b1a22a188205a84090d3a294347a846180efd755cf1a3c848e3e7"

_BUILD = """\
# The companion binary and the frameworks it loads. They must travel together
# because the binary resolves frameworks using @executable_path/../Frameworks.
# A target that takes only bin/idb_companion will produce a binary that
# cannot start.
filegroup(
    name = "companion",
    srcs = ["bin/idb_companion"] + glob(["Frameworks/**"], allow_empty = False),
    visibility = ["//visibility:public"],
)
"""

def _idb_companion_repo_impl(rctx):
    if not rctx.os.name.lower().startswith("mac"):
        # This is not a failure. //cmd/idb marks itself incompatible on
        # non-macOS systems, but the fetch step must still complete analysis.
        rctx.file("BUILD.bazel", 'filegroup(name = "companion", visibility = ["//visibility:public"])\n')
        return

    rctx.download_and_extract(
        url = "https://github.com/facebook/idb/releases/download/v{v}/idb-companion.universal.tar.gz".format(v = _VERSION),
        sha256 = _SHA256,
        stripPrefix = "idb-companion.universal",
    )
    rctx.file("BUILD.bazel", _BUILD)

_idb_companion_repo = repository_rule(implementation = _idb_companion_repo_impl)

def _idb_companion_ext_impl(_mctx):
    _idb_companion_repo(name = "idb_companion")

idb_companion = module_extension(implementation = _idb_companion_ext_impl)
