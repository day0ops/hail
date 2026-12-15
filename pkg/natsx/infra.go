package natsx

import (
	"context"
	"fmt"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// Stream and bucket names.
const (
	RidesStream = "RIDES"
	OpsStream   = "OPS"

	DriverPositionsBucket   = "driver_positions"
	DriverAssignmentsBucket = "driver_assignments"
	ActiveRidesBucket       = "active_rides"
	JoinBucket              = "join"
)

const (
	ridesMaxAge = 24 * time.Hour
	opsMaxAge   = time.Hour
)

// EnsureInfra creates or updates every stream and KV bucket a Hail
// service depends on, with replicas stream/KV replicas in clustered
// JetStream. It is safe to call from every service's startup and to call
// repeatedly: an existing stream or bucket is updated in place to match the
// config below.
func EnsureInfra(ctx context.Context, js jetstream.JetStream, replicas int) error {
	streams := []jetstream.StreamConfig{
		{
			Name:      RidesStream,
			Subjects:  []string{"trips.*", "payments.*"},
			Storage:   jetstream.FileStorage,
			MaxAge:    ridesMaxAge,
			Replicas:  replicas,
			Retention: jetstream.LimitsPolicy,
		},
		{
			Name:      OpsStream,
			Subjects:  []string{"ops.>"},
			Storage:   jetstream.MemoryStorage,
			MaxAge:    opsMaxAge,
			Replicas:  replicas,
			Retention: jetstream.LimitsPolicy,
		},
	}
	for _, cfg := range streams {
		if _, err := js.CreateOrUpdateStream(ctx, cfg); err != nil {
			return fmt.Errorf("natsx: ensure stream %s: %w", cfg.Name, err)
		}
	}

	buckets := []jetstream.KeyValueConfig{
		{
			Bucket:   DriverPositionsBucket,
			History:  1,
			TTL:      positionsTTL,
			Replicas: replicas,
		},
		{
			Bucket:   DriverAssignmentsBucket,
			TTL:      reservationTTL,
			Replicas: replicas,
		},
		{
			Bucket:   ActiveRidesBucket,
			TTL:      reservationTTL,
			Replicas: replicas,
		},
		{
			Bucket:   JoinBucket,
			History:  1,
			Replicas: replicas,
		},
	}
	for _, cfg := range buckets {
		if _, err := js.CreateOrUpdateKeyValue(ctx, cfg); err != nil {
			return fmt.Errorf("natsx: ensure bucket %s: %w", cfg.Bucket, err)
		}
	}

	return nil
}
