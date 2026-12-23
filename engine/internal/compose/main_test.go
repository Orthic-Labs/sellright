package compose_test

import (
	"os"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/imagecodec"
)

// The engine starts its own binary for every picture. Here that is this test.
func TestMain(m *testing.M) {
	imagecodec.Child()
	os.Exit(m.Run())
}
