// Package idb provides the Go bindings for the idb_companion gRPC API.
//
// Bazel generates the Go code at build time with the //idb:idb target, from
// the idb.proto in this directory. The generated code is not checked into
// version control, so standard go tooling sees only this one file here.
// Build this package with Bazel.
package idb
