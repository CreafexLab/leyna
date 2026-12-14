//go:build unix && !linux

package daemon

// isMemoryFS is only implemented on Linux; the daemon is a Linux service.
// Other platforms must pass --allow-disk-runtime (tests and demos).
func isMemoryFS(string) (bool, error) { return false, nil }
