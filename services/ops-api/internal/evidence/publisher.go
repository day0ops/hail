package evidence

import (
	"context"
	"log"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/day0ops/hail/pkg/api"
	"github.com/day0ops/hail/pkg/natsx"
)

// publishTimeout bounds a best-effort OPS publish made while the engine
// holds its lock.
const publishTimeout = 2 * time.Second

// Publisher publishes ops-api's own OPS events, so the feed and evidence
// read them back on the same path as every other service's.
type Publisher struct {
	JS jetstream.JetStream
}

// PublishStep publishes ops.step for scenario moving to step (0 when
// reverted). A failure is logged, never returned: telemetry must not fail
// a step. It ignores ctx's cancellation, since the step it reports has
// already been applied.
func (p Publisher) PublishStep(ctx context.Context, scenario string, step int, label string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), publishTimeout)
	defer cancel()
	ev := StepEvent{Scenario: scenario, Step: step, Label: label, At: time.Now().UTC()}
	if err := natsx.Publish(ctx, p.JS, StepSubject, ev); err != nil {
		log.Printf("ops-api: %v", err)
	}
}

// PublishProbe publishes ops.probe for one rogue probe result. Like
// PublishStep it only logs a failure and ignores ctx's cancellation.
func (p Publisher) PublishProbe(ctx context.Context, res api.ProbeResult) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), publishTimeout)
	defer cancel()
	if err := natsx.Publish(ctx, p.JS, ProbeSubject, res); err != nil {
		log.Printf("ops-api: %v", err)
	}
}
