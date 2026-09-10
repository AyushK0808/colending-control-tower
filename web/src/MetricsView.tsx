import { useCallback, useEffect, useState } from "react";

import { ApiError, api } from "./api";

interface MeasureValue {
  count: number;
  inr: string;
  rate_of_total?: number;
}

interface Scorecard {
  seed: string;
  generated_at: string;
  phase1: {
    exact_match_rate: MeasureValue;
    composite_match_rate: MeasureValue;
    false_match_exposure: MeasureValue;
    exception_coverage_pct: number;
    straight_through_rate: number;
    control_total_integrity: { balanced_batches: number; unbalanced_batches: number; unaccounted_inr: string };
  };
  phase2: {
    probable_match_precision: number | null;
    probable_match_recall: number | null;
    classification_quality: unknown;
    time_to_detect: unknown;
    performance_and_cost?: {
      runs: number;
      total_dataset_size: number;
      total_run_time_ms: number;
      peak_memory_bytes: number;
      test_environment: string;
    };
  };
}

/**
 * Metrics: Phase 1 and Phase 2, structurally separate panels with separate
 * data sources — brief §9's separation rule made a property of the layout,
 * not merely a heading. Phase 2 numbers are null/zero until the milestone
 * that produces them exists (M11 for probable-match precision/recall), and
 * are shown that way rather than defaulted to something that looks earned.
 */
export function MetricsView() {
  const [seed, setSeed] = useState("seed-a");
  const [sc, setSc] = useState<Scorecard | null>(null);
  const [error, setError] = useState<string | null>(null);

  const load = useCallback(async () => {
    setError(null);
    setSc(null);
    try {
      setSc((await api.scorecard(seed)) as Scorecard);
    } catch (e) {
      setError(e instanceof ApiError ? e.message : "could not load the scorecard");
    }
  }, [seed]);

  useEffect(() => {
    void load();
  }, [load]);

  return (
    <>
      <h1>Metrics</h1>
      <p className="page-lede">
        The brief §9 scorecard, produced by <code>ctl evaluate</code> — the only code path that
        reads generator ground truth. Phase 1 and Phase 2 are separate panels on purpose: advanced
        logic can never flatter, or hide inside, the deterministic result.
      </p>

      <div className="row">
        <select value={seed} onChange={(e) => setSeed(e.target.value)}>
          <option value="seed-a">seed-a</option>
          <option value="seed-b">seed-b</option>
        </select>
      </div>

      {error && (
        <div className="notice error" role="alert" style={{ marginTop: 12 }}>
          {error}
        </div>
      )}

      {sc && (
        <>
          <div className="panel">
            <div className="panel-head">
              <h2>Phase 1 — deterministic core</h2>
              <p>generated {sc.generated_at}</p>
            </div>
            <div className="panel-body">
              <table>
                <tbody>
                  <Row label="Exact-match rate" v={sc.phase1.exact_match_rate} />
                  <Row label="Composite-match rate" v={sc.phase1.composite_match_rate} />
                  <Row label="False-match exposure" v={sc.phase1.false_match_exposure} signal />
                  <tr>
                    <td>Exception coverage</td>
                    <td className="num mono">{(sc.phase1.exception_coverage_pct * 100).toFixed(1)}%</td>
                  </tr>
                  <tr>
                    <td>Straight-through rate</td>
                    <td className="num mono">{(sc.phase1.straight_through_rate * 100).toFixed(1)}%</td>
                  </tr>
                  <tr>
                    <td>Control-total integrity</td>
                    <td className="num mono">
                      {sc.phase1.control_total_integrity.balanced_batches} balanced,{" "}
                      {sc.phase1.control_total_integrity.unbalanced_batches} unbalanced (
                      {sc.phase1.control_total_integrity.unaccounted_inr} INR unaccounted)
                    </td>
                  </tr>
                </tbody>
              </table>
            </div>
          </div>

          <div className="panel">
            <div className="panel-head">
              <h2>Phase 2 — stretch (optional)</h2>
              <p>null until the milestone that produces it exists</p>
            </div>
            <div className="panel-body">
              <table>
                <tbody>
                  <tr>
                    <td>Probable-match precision</td>
                    <td className="num mono dim">{sc.phase2.probable_match_precision ?? "null (M11)"}</td>
                  </tr>
                  <tr>
                    <td>Probable-match recall</td>
                    <td className="num mono dim">{sc.phase2.probable_match_recall ?? "null (M11)"}</td>
                  </tr>
                  <tr>
                    <td>Classification quality</td>
                    <td className="num mono dim">{sc.phase2.classification_quality ? "—" : "null (M13)"}</td>
                  </tr>
                  <tr>
                    <td>Time to detect</td>
                    <td className="num mono dim">{sc.phase2.time_to_detect ? "—" : "null (M13)"}</td>
                  </tr>
                  <tr>
                    <td>Performance and cost</td>
                    <td className="num mono">
                      {sc.phase2.performance_and_cost
                        ? `${sc.phase2.performance_and_cost.runs} run(s), ${sc.phase2.performance_and_cost.total_run_time_ms} ms total, ${(
                            sc.phase2.performance_and_cost.peak_memory_bytes /
                            1024 /
                            1024
                          ).toFixed(1)} MB peak, ${sc.phase2.performance_and_cost.test_environment}`
                        : "no run_metrics recorded yet"}
                    </td>
                  </tr>
                </tbody>
              </table>
            </div>
          </div>
        </>
      )}
    </>
  );
}

function Row({ label, v, signal }: { label: string; v: MeasureValue; signal?: boolean }) {
  return (
    <tr>
      <td>{label}</td>
      <td className={`num mono ${signal && v.count > 0 ? "unaccounted-nonzero" : ""}`}>
        {v.count} · {v.inr} INR{v.rate_of_total !== undefined ? ` (${(v.rate_of_total * 100).toFixed(1)}%)` : ""}
      </td>
    </tr>
  );
}
