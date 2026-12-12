// Package api holds the HTTP request and response bodies exchanged between
// Hail services, and the trip lifecycle states those bodies carry. Both
// sides of every service boundary import these types, so a contract change
// that one side misses is a compile error rather than a runtime mismatch.
package api
