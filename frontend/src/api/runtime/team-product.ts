/**
 * Product Template/Run APIs share this stable facade.
 * Focused implementations live in adjacent modules; this path remains the
 * public import surface for all Team Product operations.
 */
export * from "./team-product-templates";
export * from "./team-product-runs";
export * from "./team-product-run-plan";
export * from "./team-product-run-artifacts";
export * from "./team-product-run-lifecycle";
export * from "./team-role-presets";
export { isRuntimeTeamProductCapabilitySupported } from "./team-product-helpers";
