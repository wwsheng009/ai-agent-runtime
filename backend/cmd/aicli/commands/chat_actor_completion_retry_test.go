package commands

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRetryLocalDirectChildReportRetriesAtCompletionOwner(t *testing.T) {
	transient := errors.New("temporary mailbox write failure")
	attempts := 0
	err := retryLocalDirectChildReport(context.Background(), func(context.Context) error {
		attempts++
		if attempts == 1 {
			return transient
		}
		return nil
	})
	require.NoError(t, err)
	require.Equal(t, 2, attempts)
}

func TestRetryLocalDirectChildReportBoundsPersistentFailure(t *testing.T) {
	failure := errors.New("mailbox remains unavailable")
	attempts := 0
	err := retryLocalDirectChildReport(context.Background(), func(context.Context) error {
		attempts++
		return failure
	})
	require.ErrorIs(t, err, failure)
	require.Equal(t, 3, attempts)
}
