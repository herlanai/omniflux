//go:build !purego && !race

package omniflux

// The pattern is "&" plus a nonempty key. Verify the complete pattern
// in Go for all 16 possible starts, including matches crossing the block.
func queryWindow(raw, pattern string) (int, int) {
	n := len(pattern) - 1
	if len(raw) < 32+n {
		return 0, len(raw)
	}
	skip := skipQueryBlocks(raw, n, pattern[n-1], pattern[n])
	return skip, min(len(raw), skip+16+n)
}

//go:noescape
func skipQueryBlocks(raw string, n int, prev, last byte) int
