// Package store persists the history projection: one rides row per
// finished trip in Postgres, merged from its terminal trip event and its
// payment outcome in whichever order they arrive.
package store

import (
	"context"
	"errors"
	"fmt"
	"time"
	_ "time/tzdata" // zone lookup must not depend on the image having tzdata

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"

	"github.com/day0ops/hail/pkg/events"
	"github.com/day0ops/hail/services/history-service/migrations"
)

// Ride statuses, one per terminal trip event.
const (
	StatusCompleted = "completed"
	StatusCancelled = "cancelled"
	StatusNoDriver  = "no_driver"
)

// Payment statuses. A completed ride is pending until its payment outcome
// arrives; rides that never complete have none.
const (
	PaymentPending = "pending"
	PaymentPaid    = "paid"
	PaymentFailed  = "failed"
	PaymentNone    = "none"
)

// ErrNotFound is returned by Get when the rider has no such ride.
var ErrNotFound = errors.New("store: ride not found")

// Ride is one finished trip as a rider's history shows it.
type Ride struct {
	TripID          string
	RiderID         string
	Guest           bool
	Status          string
	Pickup          events.Place
	Dropoff         events.Place
	RequestedAt     time.Time
	StartedAt       *time.Time
	EndedAt         time.Time
	DurationSeconds int64
	DistanceMeters  int64
	FareCents       int64
	Currency        string
	PricingVersion  string
	// Driver is nil when no driver was ever assigned.
	Driver        *Driver
	PaymentStatus string
	// ProviderRef is empty until a payment is captured.
	ProviderRef string
}

// Driver is the driver of a ride, as described when assigned.
type Driver struct {
	Name  string
	Car   string
	Color string
	Plate string
}

// Cursor marks a position in a rider's history, newest first. List returns
// rides strictly after it.
type Cursor struct {
	EndedAt time.Time
	TripID  string
}

// Store reads and writes the rides table.
type Store struct {
	Pool *pgxpool.Pool
}

// NewPool opens a pool whose connections carry seedTimeZone, an IANA zone
// name, as the hail.seed_time_zone setting that the seed migration reads.
// It returns an error for an unknown zone. Like pgxpool.New it connects
// lazily.
func NewPool(ctx context.Context, databaseURL, seedTimeZone string) (*pgxpool.Pool, error) {
	if _, err := time.LoadLocation(seedTimeZone); err != nil || seedTimeZone == "" || seedTimeZone == "Local" {
		return nil, fmt.Errorf("store: unknown seed time zone %q (want an IANA name such as Europe/Berlin)", seedTimeZone)
	}
	cfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("store: parse database url: %w", err)
	}
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "SELECT set_config('hail.seed_time_zone', $1, false)", seedTimeZone)
		return err
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("store: open pool: %w", err)
	}
	return pool, nil
}

// Migrate applies every pending migration to the database behind pool. It
// holds a Postgres advisory lock while running, so concurrent callers
// apply each migration once.
func Migrate(ctx context.Context, pool *pgxpool.Pool) error {
	locker, err := lock.NewPostgresSessionLocker()
	if err != nil {
		return fmt.Errorf("store: migration locker: %w", err)
	}
	db := stdlib.OpenDBFromPool(pool)
	// Closing only releases db's handle; the pool stays open.
	defer func() { _ = db.Close() }()
	provider, err := goose.NewProvider(goose.DialectPostgres, db, migrations.FS, goose.WithSessionLocker(locker))
	if err != nil {
		return fmt.Errorf("store: migration provider: %w", err)
	}
	if _, err := provider.Up(ctx); err != nil {
		return fmt.Errorf("store: migrate: %w", err)
	}
	return nil
}

// UpsertTerminal records tripID's terminal event: its status, summary sum
// and durationSeconds. Every trip column is (re)written; the payment
// columns are only set when the row is new, so a payment recorded first is
// kept.
func (s *Store) UpsertTerminal(ctx context.Context, tripID string, status string, sum events.TripSummary, durationSeconds int64) error {
	payment := PaymentNone
	if status == StatusCompleted {
		payment = PaymentPending
	}
	var name, car, color, plate *string
	if d := sum.Driver; d != nil {
		name, car, color, plate = &d.Name, &d.Car, &d.Color, &d.Plate
	}
	_, err := s.Pool.Exec(ctx, `
		INSERT INTO rides (
			trip_id, rider_id, guest, status,
			pickup_lat, pickup_lng, pickup_label, dropoff_lat, dropoff_lng, dropoff_label,
			requested_at, started_at, ended_at, duration_seconds, distance_meters,
			fare_cents, currency, pricing_version,
			driver_name, driver_car, driver_color, driver_plate,
			payment_status
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23)
		ON CONFLICT (trip_id) DO UPDATE SET
			rider_id = EXCLUDED.rider_id,
			guest = EXCLUDED.guest,
			status = EXCLUDED.status,
			pickup_lat = EXCLUDED.pickup_lat,
			pickup_lng = EXCLUDED.pickup_lng,
			pickup_label = EXCLUDED.pickup_label,
			dropoff_lat = EXCLUDED.dropoff_lat,
			dropoff_lng = EXCLUDED.dropoff_lng,
			dropoff_label = EXCLUDED.dropoff_label,
			requested_at = EXCLUDED.requested_at,
			started_at = EXCLUDED.started_at,
			ended_at = EXCLUDED.ended_at,
			duration_seconds = EXCLUDED.duration_seconds,
			distance_meters = EXCLUDED.distance_meters,
			fare_cents = EXCLUDED.fare_cents,
			currency = EXCLUDED.currency,
			pricing_version = EXCLUDED.pricing_version,
			driver_name = EXCLUDED.driver_name,
			driver_car = EXCLUDED.driver_car,
			driver_color = EXCLUDED.driver_color,
			driver_plate = EXCLUDED.driver_plate,
			updated_at = now()`,
		tripID, sum.RiderID, sum.Guest, status,
		sum.Pickup.Lat, sum.Pickup.Lng, sum.Pickup.Label, sum.Dropoff.Lat, sum.Dropoff.Lng, sum.Dropoff.Label,
		sum.RequestedAt, sum.StartedAt, sum.EndedAt, durationSeconds, sum.DistanceMeters,
		sum.FareCents, sum.Currency, sum.PricingVersion,
		name, car, color, plate,
		payment,
	)
	if err != nil {
		return fmt.Errorf("store: upsert terminal %s: %w", tripID, err)
	}
	return nil
}

// UpsertPayment records a trip's payment outcome, status PaymentPaid or
// PaymentFailed, and providerRef ("" for none). It creates a payment-only
// row when the terminal event has not been recorded yet.
func (s *Store) UpsertPayment(ctx context.Context, tripID string, status string, providerRef string) error {
	var ref *string
	if providerRef != "" {
		ref = &providerRef
	}
	_, err := s.Pool.Exec(ctx, `
		INSERT INTO rides (trip_id, payment_status, provider_ref) VALUES ($1, $2, $3)
		ON CONFLICT (trip_id) DO UPDATE SET
			payment_status = EXCLUDED.payment_status,
			provider_ref = EXCLUDED.provider_ref,
			updated_at = now()`,
		tripID, status, ref,
	)
	if err != nil {
		return fmt.Errorf("store: upsert payment %s: %w", tripID, err)
	}
	return nil
}

const rideColumns = `trip_id, rider_id, guest, status,
	pickup_lat, pickup_lng, pickup_label, dropoff_lat, dropoff_lng, dropoff_label,
	requested_at, started_at, ended_at, duration_seconds, distance_meters,
	fare_cents, currency, pricing_version,
	driver_name, driver_car, driver_color, driver_plate,
	payment_status, provider_ref`

// List returns up to limit of riderID's rides, newest first, starting after
// before (nil for the newest). The returned cursor is nil on the last page.
func (s *Store) List(ctx context.Context, riderID string, before *Cursor, limit int) ([]Ride, *Cursor, error) {
	if limit < 1 {
		return nil, nil, fmt.Errorf("store: list limit %d must be positive", limit)
	}
	var endedAt *time.Time
	var tripID string
	if before != nil {
		endedAt, tripID = &before.EndedAt, before.TripID
	}
	rows, err := s.Pool.Query(ctx, `
		SELECT `+rideColumns+` FROM rides
		WHERE rider_id = $1 AND status IS NOT NULL
			AND ($2::timestamptz IS NULL OR (ended_at, trip_id) < ($2, $3))
		ORDER BY ended_at DESC, trip_id DESC
		LIMIT $4`,
		riderID, endedAt, tripID, limit+1,
	)
	if err != nil {
		return nil, nil, fmt.Errorf("store: list %s: %w", riderID, err)
	}
	rides, err := pgx.CollectRows(rows, scanRide)
	if err != nil {
		return nil, nil, fmt.Errorf("store: list %s: %w", riderID, err)
	}
	if len(rides) <= limit {
		return rides, nil, nil
	}
	rides = rides[:limit]
	last := rides[limit-1]
	return rides, &Cursor{EndedAt: last.EndedAt, TripID: last.TripID}, nil
}

// Get returns riderID's ride tripID, or ErrNotFound.
func (s *Store) Get(ctx context.Context, riderID, tripID string) (Ride, error) {
	rows, err := s.Pool.Query(ctx, `
		SELECT `+rideColumns+` FROM rides
		WHERE trip_id = $1 AND rider_id = $2 AND status IS NOT NULL`,
		tripID, riderID,
	)
	if err != nil {
		return Ride{}, fmt.Errorf("store: get %s: %w", tripID, err)
	}
	r, err := pgx.CollectExactlyOneRow(rows, scanRide)
	if errors.Is(err, pgx.ErrNoRows) {
		return Ride{}, ErrNotFound
	}
	if err != nil {
		return Ride{}, fmt.Errorf("store: get %s: %w", tripID, err)
	}
	return r, nil
}

// DeleteRider deletes every row of riderID and returns how many it deleted.
func (s *Store) DeleteRider(ctx context.Context, riderID string) (int64, error) {
	tag, err := s.Pool.Exec(ctx, `DELETE FROM rides WHERE rider_id = $1`, riderID)
	if err != nil {
		return 0, fmt.Errorf("store: delete rider %s: %w", riderID, err)
	}
	return tag.RowsAffected(), nil
}

// StalePaymentOnlyAge is how long a payment-only row (status still NULL)
// may wait for its terminal event before DeleteGuests prunes it.
const StalePaymentOnlyAge = time.Minute

// DeleteGuests deletes every guest's rows, plus payment-only rows older
// than StalePaymentOnlyAge: those carry no rider, so a guest's could not be
// told apart, and after a reset purges RIDES their terminal event never
// comes. It returns how many rows it deleted.
func (s *Store) DeleteGuests(ctx context.Context) (int64, error) {
	tag, err := s.Pool.Exec(ctx, `
		DELETE FROM rides
		WHERE guest OR (status IS NULL AND updated_at < now() - make_interval(secs => $1))`,
		StalePaymentOnlyAge.Seconds())
	if err != nil {
		return 0, fmt.Errorf("store: delete guests: %w", err)
	}
	return tag.RowsAffected(), nil
}

// Ping checks that the database answers.
func (s *Store) Ping(ctx context.Context) error {
	if err := s.Pool.Ping(ctx); err != nil {
		return fmt.Errorf("store: ping: %w", err)
	}
	return nil
}

func scanRide(row pgx.CollectableRow) (Ride, error) {
	var (
		r                       Ride
		startedAt               *time.Time
		name, car, color, plate *string
		providerRef             *string
	)
	err := row.Scan(
		&r.TripID, &r.RiderID, &r.Guest, &r.Status,
		&r.Pickup.Lat, &r.Pickup.Lng, &r.Pickup.Label, &r.Dropoff.Lat, &r.Dropoff.Lng, &r.Dropoff.Label,
		&r.RequestedAt, &startedAt, &r.EndedAt, &r.DurationSeconds, &r.DistanceMeters,
		&r.FareCents, &r.Currency, &r.PricingVersion,
		&name, &car, &color, &plate,
		&r.PaymentStatus, &providerRef,
	)
	if err != nil {
		return Ride{}, err
	}
	r.RequestedAt = r.RequestedAt.UTC()
	r.EndedAt = r.EndedAt.UTC()
	if startedAt != nil {
		t := startedAt.UTC()
		r.StartedAt = &t
	}
	if name != nil {
		r.Driver = &Driver{Name: *name, Car: deref(car), Color: deref(color), Plate: deref(plate)}
	}
	r.ProviderRef = deref(providerRef)
	return r, nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
