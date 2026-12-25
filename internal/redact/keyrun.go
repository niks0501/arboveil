package redact

import "bytes"

// keyPrefixes are what the live-key patterns start with.
var keyPrefixes = [][]byte{
	[]byte("sk_live_"), []byte("rk_live_"), []byte("pk_live_"), []byte("AKIA"),
	[]byte("ghp_"), []byte("gho_"), []byte("ghu_"), []byte("ghs_"), []byte("ghr_"),
	[]byte("xox"), []byte("SG."), []byte("sk-"),
}

// KeyRun follows the token at the end of a stream and remembers whether it holds
// a live-key prefix, so that a cut inside a long key cannot expose the rest.
type KeyRun struct {
	recent [8]byte
	key    bool
}

func isKeyByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_' || b == '-' || b == '.'
}

// Feed advances over the next bytes of the stream.
func (r *KeyRun) Feed(p []byte) {
	for _, b := range p {
		if !isKeyByte(b) {
			*r = KeyRun{}
			continue
		}
		if r.key {
			continue
		}
		copy(r.recent[:], r.recent[1:])
		r.recent[len(r.recent)-1] = b
		for _, prefix := range keyPrefixes {
			r.key = r.key || bytes.HasSuffix(r.recent[:], prefix)
		}
	}
}

// Continue is how many leading bytes of rest still belong to a live key.
func (r KeyRun) Continue(rest []byte) int {
	n := 0
	for n < len(rest) && isKeyByte(rest[n]) {
		n++
	}
	r.Feed(rest[:n])
	if !r.key {
		return 0
	}
	return n
}
