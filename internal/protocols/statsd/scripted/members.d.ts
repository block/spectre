// The StatsD part of the spectre script API. It augments the shared Egress interface.
declare module "spectre" {
  /** A StatsD metric type. Timers, histograms and distributions are compared alike. */
  export type MetricType = "counter" | "gauge" | "timer" | "histogram" | "distribution" | "set";
  /** A series as one side sent it, or as an earlier rule mapped it. A tag without a value has the value "". */
  export interface Metric {
    readonly name: string;
    readonly type: MetricType;
    readonly tags: Readonly<Record<string, string>>;
  }
  /** The series a metric is paired as. Leaving out tags keeps the metric's own; the type is always the metric's. */
  export interface MetricIdentity {
    name: string;
    tags?: Record<string, string>;
  }
  /** The series a metric becomes. Scale multiplies its values. */
  export interface MappedMetric extends MetricIdentity {
    scale?: number;
  }
  /** Selects by a tag's value, or by a function of it, which receives undefined when the tag is absent. */
  type TagSelect = string | ((value: string | undefined) => boolean);
  /** How far a statistic may differ, in fractions of the reference's value: 0.1 is 10%. A bound left out is 0. */
  export interface Tolerance {
    /** Fails when the candidate is more than this fraction above the reference. */
    upper?: number;
    /** Fails when the candidate is more than this fraction below the reference. */
    lower?: number;
    /** Widens both bounds by this amount in the statistic's own units, such as 1 for 1ms of a timer. */
    slack?: number;
  }
  /** The statistics a rule checks in each window. A series is checked on the statistics its type has. */
  export interface MetricComparison {
    /** A counter's total. */
    total?: Tolerance;
    /** A gauge's mean. */
    mean?: Tolerance;
    /** How many distinct members a set has. */
    members?: Tolerance;
    /** How many values a timer, histogram or distribution has. */
    count?: Tolerance;
    /** Percentiles of a timer, histogram or distribution. */
    p50?: Tolerance;
    p75?: Tolerance;
    p90?: Tolerance;
    p95?: Tolerance;
    p99?: Tolerance;
  }
  /** A series' statistics in one window. Only the statistics the series' type has are present, and none of the percentiles when a mapped scale made a value too large for them. */
  export interface MetricStatistics {
    total?: number;
    mean?: number;
    members?: number;
    count?: number;
    p50?: number;
    p75?: number;
    p90?: number;
    p95?: number;
    p99?: number;
  }
  /** Selects metrics of both sides. Rules apply in declaration order; a series that no rule decides is matched. */
  export interface EgressStatsDRule {
    /** Narrows the rule to metrics whose tag matches. */
    tag(name: string, select: TagSelect): EgressStatsDRule;
    /** Lets the candidate leave out the selected series, which then pass without quarantine. */
    optional(): EgressStatsDRule;
    /** Maps each side's selected metrics, then applies the later rules to the result. Use ignore() to drop a series. */
    map(mapping: (metric: Metric, side: Side) => MappedMetric): void;
    /** Pairs the selected series by the metric, or by what normalise returns for it, and expects every statistic to be equal. */
    match(normalise?: (metric: Metric) => MetricIdentity): void;
    /** Expects both sides to send the selected series, and checks the comparison's statistics, or the function of both sides' statistics in each window. */
    compare(check: MetricComparison | ((reference: MetricStatistics, candidate: MetricStatistics) => boolean)): void;
    /** Drops the selected series from both sides, so they are neither compared nor expected. */
    ignore(): void;
  }
  export interface Egress {
    /** Starts a rule for metrics named like the pattern: "*" matches within a dot-separated segment and "**" across segments. */
    statsd(pattern: string): EgressStatsDRule;
  }
}
