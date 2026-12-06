package model

import (
	"crypto/rand"
	"fmt"
	"math/big"
)

// Generate is a secret option's generate: a value made on the operator's machine at the unit's
// first create, of letters and digits, with at least so many of each kind.
type Generate struct {
	Length    int `yaml:"length"`
	MinUpper  int `yaml:"min_upper"`
	MinLower  int `yaml:"min_lower"`
	MinDigits int `yaml:"min_digits"`
}

// The bounds of a generated value's length.
const (
	MinGenerateLength = 12
	MaxGenerateLength = 128
)

const (
	upper  = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	lower  = "abcdefghijklmnopqrstuvwxyz"
	digits = "0123456789"
)

// check refuses a generate whose length is out of bounds or shorter than its minimums together.
func (g Generate) check() error {
	if g.Length < MinGenerateLength || g.Length > MaxGenerateLength {
		return fmt.Errorf("length %d: from %d to %d", g.Length, MinGenerateLength, MaxGenerateLength)
	}
	if g.MinUpper < 0 || g.MinLower < 0 || g.MinDigits < 0 {
		return fmt.Errorf("a minimum is 0 or more")
	}
	if n := g.MinUpper + g.MinLower + g.MinDigits; n > g.Length {
		return fmt.Errorf("its minimums (%d together) exceed its length %d", n, g.Length)
	}
	return nil
}

// New is a value: its minimums of each kind, the rest of any, each character drawn uniformly from
// its set by crypto/rand, then the whole shuffled.
func (g Generate) New() (string, error) {
	if err := g.check(); err != nil {
		return "", err
	}
	out := make([]byte, 0, g.Length)
	for _, part := range []struct {
		set string
		n   int
	}{{upper, g.MinUpper}, {lower, g.MinLower}, {digits, g.MinDigits}, {upper + lower + digits, g.Length - g.MinUpper - g.MinLower - g.MinDigits}} {
		for range part.n {
			i, err := randN(len(part.set))
			if err != nil {
				return "", err
			}
			out = append(out, part.set[i])
		}
	}
	for i := len(out) - 1; i > 0; i-- {
		j, err := randN(i + 1)
		if err != nil {
			return "", err
		}
		out[i], out[j] = out[j], out[i]
	}
	return string(out), nil
}

// randN is a uniform integer in [0, n), from crypto/rand (which rejects the draws that would bias it).
func randN(n int) (int, error) {
	v, err := rand.Int(rand.Reader, big.NewInt(int64(n)))
	if err != nil {
		return 0, fmt.Errorf("generate: %w", err)
	}
	return int(v.Int64()), nil
}
