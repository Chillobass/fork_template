package kafka

import (
	"context"
	"testing"

	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
)

func TestRetryable(t *testing.T) {
	if !retryable(kerr.NotLeaderForPartition) || !retryable(kerr.ThrottlingQuotaExceeded) || !retryable(kgo.ErrRecordRetries) || !retryable(kgo.ErrRecordTimeout) {
		t.Fatal("temporary errors must be retried")
	}
	if retryable(kerr.TopicAuthorizationFailed) || retryable(kerr.InvalidRecord) || retryable(context.Canceled) || retryable(nil) {
		t.Fatal("unexpected retry")
	}
}
