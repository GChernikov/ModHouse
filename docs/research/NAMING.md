# Naming

## Decision

**`modhouse`** — module
`github.com/gchernikov/modhouse`, binary `modhouse`, image `ghcr.io/gchernikov/modhouse`,
config `modhouse.yaml`, env prefix `MODHOUSE_`, state tables `modhouse_*`, directives
`-- +modhouse …`.

Tagline: **"modhouse — modules for your ClickHouse schema."**

The headline of README and VISION is the positioning, "SQL-first data model engineering for
ClickHouse" (ROADMAP, stage S, 2026-11-28); the tagline explains the name.

Why: the tool is built around modules (`modules/`, `module.yaml`, `depends_on`, layers
inside them); the name says so. `-house` links it to Click**House** and to the family of
tools around it (loghouse, graphouse, PromHouse).

Known ambiguity: Go developers may read `mod` as `go mod`; the tagline says whose
modules they are ("modules for your ClickHouse schema"). Web search for `modhouse` is crowded by
modular homes.

## Availability check (2026-11-17)

| Where | Result |
|---|---|
| GitHub repos named `modhouse` | 7, all 0–1★ and unrelated; GitHub user `modhouse` (no repositories, since 2020) — irrelevant for `gchernikov/modhouse` |
| pkg.go.dev | no packages |
| PyPI / npm / Homebrew | free |
| Docker Hub namespace `modhouse` | empty |
| ghcr `gchernikov/modhouse` | free |
| Web | `modhouse.com` registered (no site answering); `modhouse.dev`, `modhouse.io` not in DNS |

## History of the discussion

- `dwh` (working name): too generic, not searchable, and the tool is broader
  than a DWH. Renaming is cheap before the first release.
- Avoid "ClickHouse" in the name (trademark).
- Taken in the ClickHouse space: `housekeeper`, `chkit`, `chschema`, `housekit`,
  `houseplant` (so also `houseplan`), `clickstack` (ClickHouse product).
- Taken / crowded elsewhere: `townhouse`, `courtyard`, `covenant`, `bulkhead`,
  `housemates`, `cohabit` (npm), `partywall` (npm), `dwhouse`, `cowh`, `strata`,
  `joist`, `tenure`.

Rejected candidates:

| Name | Idea | Reason |
|---|---|---|
| `housemason` | builds the house from module bricks | unwanted association with masons |
| `chstrata` | strata = layers | layers only |
| `chproof` | migrations you can prove | covers one pillar only |
| `chdeed`, `housedeed` | deed = proof of ownership | ownership only; less friendly |
| `chsurveyor` | surveyor checks the building against the plan | verification only |
| `cadastre` | registry of parcels, owners and boundaries | drowns among GIS projects in search |
| `stratahouse`, `storey`, `housewright` | layers / builders | weaker meaning; partly unchecked |
| `chmesh` | data-mesh ideas (domain ownership, contracts) | an idea of ownership, not of modules |
| `tenanthouse`, `commonhouse` | one house, several tenants | long; a metaphor to explain |
| `goodfences`, `partywall` | boundaries between neighbours | playful but narrow; `partywall` taken on npm |
| `chcondo` | condominium: owned units + common elements | precise, but less friendly; `ch` prefix hurts readability |
| `chcovenant` | house rules | rules only |
| `chbulkhead` | isolation of compartments | long, engineering-flavoured |
| `codwh` | "co-DWH" | literal DWH heritage, but not self-explanatory outside DWH audiences |
| `cowarehouse` | co-warehousing: shared warehouse, own bays | most precise, but too long for a CLI |
| `dwhcoop` | DWH as a cooperative | DWH-specific; a metaphor to explain |
