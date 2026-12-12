package natsx

import (
	"fmt"
	"os"
	"strconv"
)

// replicasEnv names the environment variable carrying the JetStream
// replication factor for every stream and bucket.
const replicasEnv = "NATS_REPLICAS"

// ReplicasFromEnv returns the stream and KV replica count from NATS_REPLICAS,
// defaulting to 1 when it is unset. Every service passes it to EnsureInfra,
// so all of them must agree: one service ensuring a different count would
// rewrite the streams on every start.
func ReplicasFromEnv() (int, error) {
	v := os.Getenv(replicasEnv)
	if v == "" {
		return 1, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("natsx: %s: %w", replicasEnv, err)
	}
	if n < 1 {
		return 0, fmt.Errorf("natsx: %s must be >= 1, got %d", replicasEnv, n)
	}
	return n, nil
}
