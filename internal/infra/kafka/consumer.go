package kafka

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
)

const (
	maxPollRecords        = 16
	maxParallelPartitions = 4
	commitTimeout         = 2 * time.Second
	pollBackoff           = 250 * time.Millisecond
)

type Consumer struct {
	client *kgo.Client
	logger *slog.Logger
}

func NewConsumer(brokers []string, group, topic string, logger *slog.Logger) (*Consumer, error) {
	client, err := kgo.NewClient(kgo.SeedBrokers(brokers...), kgo.ConsumerGroup(group),
		kgo.ConsumeTopics(topic), kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()),
		kgo.DisableAutoCommit(), kgo.BlockRebalanceOnPoll())
	if err != nil {
		return nil, err
	}
	return &Consumer{client: client, logger: logger}, nil
}

// Run stops fetching on pollCtx cancellation. workCtx stays live until the drain deadline.
func (c *Consumer) Run(pollCtx, workCtx context.Context, handle func(context.Context, *kgo.Record) error) {
	defer c.Close()
	for pollCtx.Err() == nil {
		if c.poll(pollCtx, workCtx, handle) {
			select {
			case <-pollCtx.Done():
			case <-time.After(pollBackoff):
			}
		}
	}
}

func (c *Consumer) Close() { c.client.CloseAllowingRebalance() }

type partitionResult struct {
	last   *kgo.Record
	failed *kgo.Record
}

func (c *Consumer) poll(pollCtx, workCtx context.Context, handle func(context.Context, *kgo.Record) error) bool {
	fetches := c.client.PollRecords(pollCtx, maxPollRecords)
	defer c.client.AllowRebalance()
	backoff := false
	fetches.EachError(func(topic string, partition int32, err error) {
		if pollCtx.Err() == nil {
			c.logger.WarnContext(pollCtx, "Kafka fetch failed", "topic", topic, "partition", partition, "error", err)
			backoff = true
		}
	})
	if fetches.NumRecords() == 0 {
		return backoff
	}

	byPartition := make(map[int32][]*kgo.Record)
	fetches.EachRecord(func(record *kgo.Record) {
		byPartition[record.Partition] = append(byPartition[record.Partition], record)
	})
	results := make(chan partitionResult, len(byPartition))
	slots := make(chan struct{}, maxParallelPartitions)
	var workers sync.WaitGroup
	for _, records := range byPartition {
		slots <- struct{}{}
		workers.Go(func() {
			defer func() { <-slots }()
			results <- processPartition(pollCtx, workCtx, records, handle)
		})
	}
	workers.Wait()
	close(results)

	offsets := make(map[string]map[int32]kgo.EpochOffset)
	commits := make([]*kgo.Record, 0, len(byPartition))
	for result := range results {
		if result.last != nil {
			commits = append(commits, result.last)
		}
		if failed := result.failed; failed != nil {
			rewind(offsets, failed)
			backoff = true
		}
	}
	if len(commits) > 0 {
		ctx, cancel := context.WithTimeout(workCtx, commitTimeout)
		err := c.client.CommitRecords(ctx, commits...)
		cancel()
		if err != nil {
			c.logger.ErrorContext(workCtx, "Kafka offset commit failed", "error", err)
			for _, records := range byPartition {
				rewind(offsets, records[0])
			}
			backoff = true
		}
	}
	// A failed DLQ write must not permit a later record to commit past the failed one.
	c.client.SetOffsets(offsets)
	return backoff
}

func rewind(offsets map[string]map[int32]kgo.EpochOffset, record *kgo.Record) {
	if offsets[record.Topic] == nil {
		offsets[record.Topic] = make(map[int32]kgo.EpochOffset)
	}
	offsets[record.Topic][record.Partition] = kgo.EpochOffset{Epoch: record.LeaderEpoch, Offset: record.Offset}
}

func processPartition(pollCtx, workCtx context.Context, records []*kgo.Record, handle func(context.Context, *kgo.Record) error) partitionResult {
	var result partitionResult
	for _, record := range records {
		if pollCtx.Err() != nil || handle(workCtx, record) != nil {
			result.failed = record
			break
		}
		result.last = record
	}
	return result
}
