"""Hermetic fetch of idb_companion, the simulator automation server.

Downloads the pinned release and exposes it as `@idb_companion//:companion`,
which //cmd/idb spawns. No system install and no Homebrew tap; the checksum
makes the fetch reproducible.

`brew install facebook/fb/idb-companion` is this same archive and this same
checksum, so nothing is lost by fetching it here.

Two facts about the pin deserve a reader's attention.

**v1.1.8 is four years old and is still the current binary.** It is the last
release upstream cut with an artifact; the project itself is active, and anyone
wanting newer builds from source against a full Xcode. The binary loads Xcode's
private frameworks, so age is a real risk rather than a theoretical one, and
the pin is verified rather than assumed: `bazel run @rules_idb//:idb -- list`
enumerates the host's simulators, and `describe` reports the screen geometry.
Both were confirmed against Xcode 26.

**No codesign step runs here.** The Homebrew formula re-signs the dSYM shims
after install because it relocates them into the Cellar. Bazel extracts the
archive as shipped, the binary finds its frameworks through the
`@executable_path/../Frameworks` rpath, and the signatures stay valid. Adding a
`codesign` call would put the host toolchain back in the path for no gain.
"""

_VERSION = "1.1.8"

# One universal (arm64 + x86_64) archive, so there is no per-platform table.
# macOS is the only host that can run it at all.
_SHA256 = "3b72cc6a9a5b1a22a188205a84090d3a294347a846180efd755cf1a3c848e3e7"

_BUILD = """\
# The companion and the frameworks it loads. They travel together: the binary
# resolves them through @executable_path/../Frameworks, so a target that takes
# only bin/idb_companion gets a binary that cannot start.
filegroup(
    name = "companion",
    srcs = ["bin/idb_companion"] + glob(["Frameworks/**"], allow_empty = False),
    visibility = ["//visibility:public"],
)
"""

def _idb_companion_repo_impl(rctx):
    if not rctx.os.name.lower().startswith("mac"):
        # Not a failure: //cmd/idb marks itself incompatible off macOS. Fetching
        # must still analyze.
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
