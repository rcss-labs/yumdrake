// The runs that satisfied a job's requires block, one line per run, linked to the run's page.
import { Link } from "react-router-dom";
import type { RequiresMet } from "../../api/types";

interface RunLine {
  runId: number;
  job: string;
  environment: string;
  services: string[];
}

// One line per run, in the order the runs first appear; the services of a run are grouped on its line.
function groupByRun(met: RequiresMet[]): RunLine[] {
  const lines = new Map<number, RunLine>();
  for (const entry of met) {
    const line = lines.get(entry.run_id) ?? {
      runId: entry.run_id,
      job: entry.job,
      environment: entry.environment,
      services: [],
    };
    if (entry.service) {
      line.services.push(
        entry.version ? `${entry.service} ${entry.version}` : entry.service,
      );
    }
    lines.set(entry.run_id, line);
  }
  return [...lines.values()];
}

export function RequiredRuns({ met }: { met: RequiresMet[] | undefined }) {
  if (!met || met.length === 0) return null;
  const lines = groupByRun(met);
  return (
    <section className="required-runs" aria-labelledby="required-runs-title">
      <h2 id="required-runs-title" className="plan-title">
        Required runs
      </h2>
      <ul className="required-runs-list">
        {lines.map((line) => (
          <li key={line.runId}>
            <Link to={`/runs/${line.runId}`}>{`#${line.runId}`}</Link>
            {` of ${line.job} in ${line.environment}`}
            {line.services.length > 0 && ` (${line.services.join(", ")})`}
          </li>
        ))}
      </ul>
    </section>
  );
}
