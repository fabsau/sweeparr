package auth

import (
	"os"
	"testing"

	"golang.org/x/crypto/bcrypt"
)

func TestMain(m *testing.M) {
	if passwordBcryptCost() != defaultBcryptCost || defaultBcryptCost != 12 {
		panic("production default bcrypt cost must remain 12")
	}
	restore := SetBcryptCostForTesting(bcrypt.MinCost)
	code := m.Run()
	restore()
	os.Exit(code)
}
