package policy

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestValidateMCPServerName(t *testing.T) {
	for _, name := range []string{"github", "github-other", "my.server", "my_server", "_github", "café-docs", "A1"} {
		assert.NoError(t, ValidateMCPServerName(name), name)
	}
	for _, name := range []string{"", "github__other", "github_", "github.", "github..other", "github._other", "café", ".."} {
		assert.ErrorIs(t, ValidateMCPServerName(name), ErrInvalidMCPServerName, name)
	}
}
