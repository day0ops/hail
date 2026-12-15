-- +goose Up
-- A payment event can land before its terminal trip event, leaving a row
-- with only trip_id and the payment columns, so trip columns are nullable.
CREATE TABLE rides (
    trip_id          text PRIMARY KEY,
    rider_id         text,
    guest            boolean,
    status           text CHECK (status IN ('completed', 'cancelled', 'no_driver')),
    pickup_lat       double precision,
    pickup_lng       double precision,
    pickup_label     text,
    dropoff_lat      double precision,
    dropoff_lng      double precision,
    dropoff_label    text,
    requested_at     timestamptz,
    started_at       timestamptz,
    ended_at         timestamptz,
    duration_seconds integer,
    distance_meters  bigint,
    fare_cents       bigint,
    currency         text,
    pricing_version  text,
    driver_name      text,
    driver_car       text,
    driver_color     text,
    driver_plate     text,
    payment_status   text NOT NULL CHECK (payment_status IN ('pending', 'paid', 'failed', 'none')),
    provider_ref     text
);

CREATE INDEX rides_rider_ended ON rides (rider_id, ended_at DESC, trip_id DESC);

-- +goose Down
DROP TABLE rides;
