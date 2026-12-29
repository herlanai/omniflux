//go:build !arm64 || purego || race

package omniflux

// Search the entire query with strings.Index on the portable path.
func queryWindow(raw, pattern string) (int, int) { return 0, len(raw) }
