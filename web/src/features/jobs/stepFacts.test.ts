import { describe, expect, it } from "vitest";
import type { JobStep } from "../../api/types";
import { stepFacts } from "./stepFacts";

const route53Step = (over: Partial<JobStep>): JobStep =>
  ({ name: "shift", use: "route53-record", max_parallel: 0, timeout: 0, ...over }) as JobStep;

describe("stepFacts for route53-record", () => {
  it.each([
    [
      "names the zone with its account, the record and its type, and the weight of each set identifier",
      { zone: "Z1", zone_account: "222222222222", record: "app.example.com", type: "A", weights: { blue: 0, green: 100 } },
      ["Zone: Z1 (account 222222222222)", "Record: app.example.com (A)", "Weights: blue 0, green 100"],
    ],
    [
      "leaves the account out when the zone is in the environment's account",
      { zone: "Z1", record: "app.example.com", type: "A", weights: { blue: 100 } },
      ["Zone: Z1", "Record: app.example.com (A)", "Weights: blue 100"],
    ],
  ] as [string, Partial<JobStep>, string[]][])("%s", (_name, overrides, expected) => {
    expect(stepFacts(route53Step(overrides))).toEqual(expected);
  });

  it("names the alias target, its zone and whether its health is evaluated", () => {
    const facts = stepFacts(
      route53Step({
        zone: "Z1",
        record: "app.example.com",
        type: "A",
        alias_target: { name: "green.elb.example.com", zone: "Z2", evaluate_target_health: true },
      }),
    );
    expect(facts).toContain("Alias target: green.elb.example.com, zone Z2, evaluate target health yes");
  });
});

describe("stepFacts for the terragrunt steps", () => {
  const terragruntStep = (over: Partial<JobStep>): JobStep =>
    ({ name: "net", use: "terragrunt-plan", max_parallel: 0, timeout: 0, from: "app", path: "prod/net", run_in: "fargate", ...over }) as JobStep;

  it("names the folder, the unit or folder of units, the run location and the expectation of a plan", () => {
    expect(stepFacts(terragruntStep({ expect: "no-changes" }))).toEqual([
      "From: app",
      "Path: prod/net",
      "Run location: fargate",
      "Expect: no-changes",
    ]);
  });

  it("names every unit under the path and whether destroy is allowed for an apply", () => {
    expect(
      stepFacts(terragruntStep({ use: "terragrunt-apply", path: "prod", all: true, allow_destroy: false })),
    ).toEqual([
      "From: app",
      "Path: prod",
      "Every unit under the path",
      "Run location: fargate",
      "Allows destroy: no",
    ]);
  });
});

describe("stepFacts for the eks steps", () => {
  const eksStep = (over: Partial<JobStep>): JobStep =>
    ({ name: "upgrade", use: "eks-nodegroup", max_parallel: 0, timeout: 0, run_in: "prod-eu", ...over }) as JobStep;

  it("names the cluster, node group, the Kubernetes and release versions of an update-version, and the run location", () => {
    expect(
      stepFacts(
        eksStep({
          do: "update-version",
          eks: { cluster: "prod-1", nodegroup: "workers", kubernetes_version: "1.30", release_version: "1.30.4-20241109" },
        }),
      ),
    ).toEqual(["Does: update-version", "Cluster: prod-1", "Node group: workers", "Kubernetes version: 1.30", "Release version: 1.30.4-20241109", "Run location: prod-eu"]);
  });

  it("names the sizes a scale sets with the cluster and node group", () => {
    expect(
      stepFacts(eksStep({ do: "scale", min: "2", max: "10", desired: "4", eks: { cluster: "prod-1", nodegroup: "workers" } })),
    ).toEqual(["Does: scale", "Sets: min 2, max 10, desired 4", "Cluster: prod-1", "Node group: workers", "Run location: prod-eu"]);
  });

  it("names the add-on, its version and how its conflicts are resolved", () => {
    expect(
      stepFacts(
        eksStep({
          use: "eks-addon",
          run_in: "prod-eu",
          eks: { cluster: "prod-1", addon: "vpc-cni", version: "v1.18.3-eksbuild.1", resolve_conflicts: "overwrite", allow_overwrite: true },
        }),
      ),
    ).toEqual(["Cluster: prod-1", "Add-on: vpc-cni", "Version: v1.18.3-eksbuild.1", "Resolve conflicts: overwrite", "Run location: prod-eu"]);
  });
});

describe("stepFacts for the helm steps", () => {
  const helmStep = (over: Partial<JobStep>): JobStep =>
    ({ name: "release", use: "helm-upgrade", max_parallel: 0, timeout: 0, run_in: "fargate", ...over }) as JobStep;

  it("names the cluster, namespace, release, chart and version, and the keys of the set values only", () => {
    expect(
      stepFacts(
        helmStep({
          helm: {
            cluster: "prod-cluster",
            namespace: "shop",
            release: "web",
            chart: "oci://registry.example.com/charts/web",
            version: "1.4.2",
            set: { "image.tag": "{tag}" },
          },
        }),
      ),
    ).toEqual([
      "Cluster: prod-cluster",
      "Namespace: shop",
      "Release: web",
      "Chart: oci://registry.example.com/charts/web",
      "Version: 1.4.2",
      "Sets: image.tag",
      "Run location: fargate",
    ]);
  });

  it("names the chart repository of a repo chart and the revision a rollback goes back to", () => {
    expect(
      stepFacts(
        helmStep({ use: "helm-rollback", helm: { cluster: "c", namespace: "n", release: "r", chart: "web", repo: "https://charts.example.com", revision: 3 } }),
      ),
    ).toEqual(["Cluster: c", "Namespace: n", "Release: r", "Chart: web", "Chart repository: https://charts.example.com", "Revision: 3", "Run location: fargate"]);
  });
});

describe("stepFacts for the k8s steps", () => {
  const k8sStep = (over: Partial<JobStep>): JobStep =>
    ({ name: "change", use: "k8s-restart", max_parallel: 0, timeout: 0, run_in: "fargate", ...over }) as JobStep;

  it("names the cluster, namespace and workload", () => {
    expect(stepFacts(k8sStep({ k8s: { cluster: "prod", namespace: "shop", workload: "deployment/api" } }))).toEqual([
      "Cluster: prod",
      "Namespace: shop",
      "Workload: deployment/api",
      "Run location: fargate",
    ]);
  });

  it("names the replicas of k8s-scale, even zero, or the bounds of an hpa", () => {
    expect(stepFacts(k8sStep({ use: "k8s-scale", k8s: { cluster: "c", namespace: "n", workload: "deployment/api", replicas: 0 } }))).toContain("Replicas: 0");
    expect(stepFacts(k8sStep({ use: "k8s-scale", k8s: { cluster: "c", namespace: "n", workload: "hpa/api", min: 2, max: 5 } }))).toEqual(
      expect.arrayContaining(["Min: 2", "Max: 5"]),
    );
  });

  it("names the workloads and the condition of k8s-wait, and the selector of k8s-shutdown", () => {
    expect(stepFacts(k8sStep({ use: "k8s-wait", k8s: { cluster: "c", namespace: "n", workloads: ["deployment/a", "job/b"], condition: "Complete" } }))).toEqual(
      expect.arrayContaining(["Workloads: deployment/a, job/b", "Condition: Complete"]),
    );
    expect(stepFacts(k8sStep({ use: "k8s-shutdown", k8s: { cluster: "c", namespace: "n", selector: "tier=web" } }))).toContain("Selector: tier=web");
  });

  it("names what k8s-apply applies and whether it prunes", () => {
    expect(stepFacts(k8sStep({ use: "k8s-apply", k8s: { cluster: "c", namespace: "n", manifests: "deploy", kustomize: true, allow_prune: true } }))).toEqual(
      expect.arrayContaining(["Manifests: deploy", "Kustomize: yes", "Prune: allowed"]),
    );
  });

  it("names the manifest or CronJob of k8s-job, and what k8s-cronjob does", () => {
    expect(stepFacts(k8sStep({ use: "k8s-job", k8s: { cluster: "c", namespace: "n", manifest: "deploy/migrate.yaml" } }))).toContain("Manifest: deploy/migrate.yaml");
    expect(stepFacts(k8sStep({ use: "k8s-job", k8s: { cluster: "c", namespace: "n", from_cronjob: "nightly" } }))).toContain("From CronJob: nightly");
    expect(stepFacts(k8sStep({ use: "k8s-cronjob", k8s: { cluster: "c", namespace: "n", cronjob: "nightly", do: "trigger", wait: true } }))).toEqual(
      expect.arrayContaining(["CronJob: nightly", "Does: trigger", "Waits for the Job"]),
    );
  });
});

describe("stepFacts for the lambda steps", () => {
  const lambdaStep = (over: Partial<JobStep>): JobStep =>
    ({ name: "fn", use: "lambda-alias", max_parallel: 0, timeout: 0, ...over }) as JobStep;

  it("names the alias and the version lambda-alias points it at", () => {
    expect(stepFacts(lambdaStep({ alias: "live", lambda: { to: { version: "42" } } }))).toEqual([
      "Alias: live",
      "To: version 42",
    ]);
  });

  it("names the alias or the deploy step a lambda-alias or lambda-shift takes its version from", () => {
    expect(stepFacts(lambdaStep({ alias: "live", lambda: { to: { alias: "green" } } }))).toContain("To: alias green");
    expect(stepFacts(lambdaStep({ use: "lambda-shift", alias: "live", lambda: { to: { step: "deploy" } } }))).toContain(
      "To: the version of step deploy",
    );
  });

  it("words a lambda-shift's steps, interval and check", () => {
    expect(
      stepFacts(
        lambdaStep({
          use: "lambda-shift",
          alias: "live",
          lambda: {
            to: { step: "deploy" },
            steps: [10, 50, 100],
            interval: 300_000_000_000,
            check: { max_error_rate: 1, max_p99_ms: 500 },
          },
        }),
      ),
    ).toEqual([
      "Alias: live",
      "To: the version of step deploy",
      "Steps: 10% → 50% → 100%",
      "Interval: 5 minutes",
      "Conditions: error rate at most 1%, p99 at most 500 ms",
    ]);
  });

  it("words lambda-check's qualifier, window and conditions, including zero bounds and waiting", () => {
    expect(
      stepFacts(
        lambdaStep({
          use: "lambda-check",
          qualifier: "live",
          lambda: {
            check: {
              window: 300_000_000_000,
              max_throttles: 0,
              alarms: ["orders-5xx"],
              allow_insufficient_data: true,
              min_invocations: 0,
              wait: true,
            },
          },
        }),
      ),
    ).toEqual([
      "Qualifier: live",
      "Window: 5 minutes",
      "Conditions: throttles at most 0, alarms orders-5xx (insufficient data allowed), no traffic needed",
      "Waits until the check passes",
    ]);
  });

  it("names the one function or the several functions a lambda step acts on", () => {
    expect(stepFacts(lambdaStep({ use: "lambda-invoke", lambda: { functions: ["orders-fn"] } }))).toEqual(["Function: orders-fn"]);
    expect(stepFacts(lambdaStep({ use: "lambda-alias", lambda: { functions: ["a", "b"], to: { version: "7" } } }))).toEqual([
      "Functions: a, b",
      "To: version 7",
    ]);
  });
});
