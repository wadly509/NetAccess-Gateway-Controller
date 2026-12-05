package protocol

import "crypto/rand"

// CodeAlphabet is the alphabet of ticket and adoption codes. It has 32
// characters, so each random byte maps to one without bias, and leaves out 0,
// 1, I and O, which are easy to confuse.
const CodeAlphabet = "23456789ABCDEFGHJKLMNPQRSTUVWXYZ"

// NewCode returns a random code of n characters from CodeAlphabet.
func NewCode(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	for i := range b {
		b[i] = CodeAlphabet[int(b[i])%len(CodeAlphabet)]
	}
	return string(b)
}
