# Portable parameterization: implementation plan

Goal: minimize operator edits without guessing historical migration intent. The catalog
is the structural source of truth; prior SQL is authoritative for authored expressions.
Generation must be deterministic and prove equivalence before publication.

## Contract

* Partition by semantic role and explicit resource scope, not by string equality alone.
* One distinct visible value in a group gets one whole-value variable, never a PREFIX.
* Several distinct values may share a delimiter-aligned prefix only for eligible roles.
  Preserve distinct suffixes and exact original values; expose the proposal for review.
* Do not infer equality of masked or unknown credentials, or expose URL secrets.
* Preserve prior expressions and names, including literals deliberately retained.
  New places may use existing compatible bindings; never silently rewrite old ones.
* Reserve all authored names; allocate remaining names in deterministic order.
* Keep the parameterization policy outside the catalog and structural proof core.
* A proof in one environment does not prove the intended coupling in other environments.
  Allow explicit splits and overrides.

## Work sequence

1. Introduce a scoped grouping primitive and focused tests (this commit).
2. Extend semantic classification: Kafka topics and groups (settings and arguments),
   eligible resource identifiers, paths and endpoints. Distinguish secret roles.
3. Plan over selected catalog objects before allocation; choose role names and
   deterministic collision suffixes. Integrate whole-value grouping in the independent
   generator and update expectations deliberately. Preserve authored binding behavior.
4. Add delimiter-aware prefix candidates for eligible roles, with a minimum of two
   distinct values, no empty suffixes, and exact expansion checks. Never split arbitrary
   hosts, URLs, credentials, comma-separated lists or Keeper templates heuristically.
5. Reuse prior bindings for new objects only when scope and expansion match uniquely;
   do not re-optimize existing SQL. Test added, deleted, changed and renamed places.
6. Share the planner with portable dump, then native refresh through metadata adapters.
   Keep existing public behavior until the replacement passes regression tests.
7. Design project-wide rename/split/merge and noninteractive rules; regenerate lock
   and validate before writing. No separate history reconstruction in the core.
8. Run real-server corpus, standalone Kafka and dictionary DDL, multi-module,
   Atomic cluster, sharded replication and Replicated database regression suites.
   Structural proof is not a Kafka delivery or external credential verification test.

## Acceptance examples

- Equal groups: reporting, reporting -> KAFKA_GROUP, no PREFIX.
- Distinct groups: prod.orders, prod.payments -> optional KAFKA_GROUP_PREFIX=prod.
  plus unchanged suffixes.
- Unrelated roles with equal strings remain distinct.
- Masked passwords remain separate unless explicitly bound by the operator.
- Existing names and expressions survive repeat generation and new objects.
- No partial result on failed proof. No production data or external writes in scratch.

The grouping primitive is initially unused by production callers; switching defaults
requires catalog-wide planning, integration tests and explicit compatibility decisions.

## Architectural boundary: native version metadata

The common catalog emitter derives SQL and structural lock entries from the prepared
ClickHouse catalog and the authored model. It does not read a native migration version.
The native refresh adapter attaches the migration boundary before its installation proof;
the existing public dump adapter retains its legacy module metadata behavior. External
catalog generation leaves the native migration marker at zero. This is an internal
separation, not a change to the on-disk lock format or a new public command.
