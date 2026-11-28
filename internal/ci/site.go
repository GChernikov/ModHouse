package main

import "context"

// zensicalVersion is the release of Zensical that builds the documentation site
// (zensical.toml; docs/ROADMAP.md, stage S): pinned, as Zensical is 0.1.x and a release
// may change how a page renders. uvx fetches it once and caches it.
const zensicalVersion = "0.1.1"

// Site builds the documentation site from docs/ into .site/, failing on a warning (a
// broken link or anchor), or with serve serves it on localhost:8000 and rebuilds it on a
// change.
func (r *Runner) Site(ctx context.Context, serve bool) error {
	args := []string{"zensical@" + zensicalVersion, "build", "--strict", "--clean"}
	if serve {
		args = []string{"zensical@" + zensicalVersion, "serve"}
	}

	return r.Run(ctx, []string{"NO_COLOR=1"}, "uvx", args...)
}
