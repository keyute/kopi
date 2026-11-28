package app

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestArgErrorReadsAsItsMessageAndMatchesSentinelAndCause(t *testing.T) {
	cause := errors.New("bad level")
	err := argError(ErrUnknownArgument, "/effort: %w", cause)
	assert.EqualError(t, err, "/effort: bad level")
	assert.ErrorIs(t, err, ErrUnknownArgument)
	assert.ErrorIs(t, err, cause)
	assert.NotErrorIs(t, err, ErrMissingArgument)
}
