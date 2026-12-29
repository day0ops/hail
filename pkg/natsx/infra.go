package natsx

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/nats-io/nats.go"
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

// ensureRetryInterval spaces KeepInfra's attempts after a reconnect, while
// JetStream may still be starting.
const ensureRetryInterval = time.Second

// KeepInfra is EnsureInfra now and after every reconnect of nc until ctx is
// done: a restarted NATS server comes back without the memory-backed OPS
// stream. It replaces nc's reconnect handler.
func KeepInfra(ctx context.Context, nc *nats.Conn, js jetstream.JetStream, replicas int) error {
	nc.SetReconnectHandler(func(*nats.Conn) {
		// Handlers run one at a time, so a retrying one would hold up the
		// connection's closed handler.
		go ensureUntilDone(ctx, js, replicas)
	})
	return EnsureInfra(ctx, js, replicas)
}

// ensureUntilDone retries EnsureInfra until it succeeds or ctx is done.
func ensureUntilDone(ctx context.Context, js jetstream.JetStream, replicas int) {
	for {
		err := EnsureInfra(ctx, js, replicas)
		if err == nil || ctx.Err() != nil {
			return
		}
		log.Printf("natsx: after reconnect: %v", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(ensureRetryInterval):
		}
	}
}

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
