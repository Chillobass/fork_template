package kafka

import (
	"context"
	"fmt"

	"github.com/twmb/franz-go/pkg/kadm"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

func (p *Producer) RegisterLag(meter metric.Meter, group, topic string) error {
	admin := kadm.NewClient(p.client)
	_, err := meter.Int64ObservableGauge("tripgo.consumer.lag", metric.WithUnit("{message}"),
		metric.WithInt64Callback(func(ctx context.Context, observer metric.Int64Observer) error {
			ctx, cancel := context.WithTimeout(ctx, publishTimeout)
			defer cancel()
			groups, err := admin.Lag(ctx, group)
			if err != nil {
				return fmt.Errorf("read consumer lag: %w", err)
			}
			lag := groups[group]
			if err := lag.Error(); err != nil {
				return fmt.Errorf("read consumer lag for %s: %w", group, err)
			}
			for _, partition := range lag.Lag[topic] {
				if partition.Err == nil {
					observer.Observe(partition.Lag, metric.WithAttributes(attribute.String("group", group),
						attribute.String("topic", topic), attribute.Int("partition", int(partition.Partition))))
				}
			}
			return nil
		}))
	return err
}
