package auth

import (
	"sync/atomic"

	"golang.org/x/crypto/bcrypt"
)

const defaultBcryptCost = 12

var testBcryptCost atomic.Int32

func passwordBcryptCost() int {
	if c := int(testBcryptCost.Load()); c >= bcrypt.MinCost && c <= bcrypt.MaxCost {
		return c
	}
	return defaultBcryptCost
}

// SetBcryptCostForTesting overrides bcrypt cost for unit tests and returns a restore func.
func SetBcryptCostForTesting(cost int) func() {
	prev := testBcryptCost.Swap(int32(cost)) //nolint:gosec // bounded bcrypt cost (4..31)
	return func() { testBcryptCost.Store(prev) }
}
