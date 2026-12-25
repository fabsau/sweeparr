package api

import (
	"testing"

	"github.com/fabsau/sweeparr/internal/auth"
	"go.uber.org/goleak"
	"golang.org/x/crypto/bcrypt"
)

func TestMain(m *testing.M) {
	restore := auth.SetBcryptCostForTesting(bcrypt.MinCost)
	defer restore()
	goleak.VerifyTestMain(m)
}
