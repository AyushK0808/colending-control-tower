-- 0008: run metrics, brief §9's performance measure and D9.
--
-- One row per command invocation ("kind": ingest, canonicalize, reconcile,
-- exception_sync, close) rather than one row per pipeline, because that is
-- how this system's commands actually run — each one its own audited step,
-- never a hidden orchestrator. stages is a jsonb array so a command that
-- internally has more than one phase (e.g. ingest: plan, write, seal) can
-- still report wall time per stage without a second table.
CREATE TABLE run_metrics (
    metrics_id           bigserial     PRIMARY KEY,
    run_id                text         NOT NULL,
    kind                  text         NOT NULL,

    started_at            timestamptz  NOT NULL,
    finished_at           timestamptz  NOT NULL,
    wall_ms               bigint       NOT NULL,

    dataset_size          integer      NOT NULL,
    rows_processed        integer      NOT NULL,
    -- A throughput figure, never a financial one — money never passes
    -- through a float anywhere in this system (internal/money), and this
    -- column is the one deliberate, documented exception to "no float in
    -- this codebase", because rows/sec is a performance measure, not a rupee.
    rows_per_sec          double precision NOT NULL,

    mem_high_water_bytes  bigint       NOT NULL,
    go_version            text         NOT NULL,
    os                    text         NOT NULL,
    arch                  text         NOT NULL,
    cpu_count             integer      NOT NULL,

    business_date         date,
    rule_version          char(64),

    stages                jsonb        NOT NULL,
    recorded_at           timestamptz  NOT NULL
);

CREATE INDEX run_metrics_run_idx  ON run_metrics (run_id);
CREATE INDEX run_metrics_kind_idx ON run_metrics (kind, recorded_at DESC);

COMMENT ON TABLE run_metrics IS
    'Brief §9 performance measure and D9: wall time per stage, rows processed, rows/sec, runtime.MemStats high-water mark, dataset size, Go version, OS/arch, CPU count. Mirrored to reports/run-metrics.json by internal/metrics.';
