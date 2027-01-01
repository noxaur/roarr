# Episode plans

**Get** and the live preview see the same releases in different orders.
A tie on value per new episode goes to the release with more new episodes,
then the higher score and finally the smaller release key. The key follows
Unicode code point order in both runtimes so the result is independent of
which indexer answered first.

A pick earns its score for each new wanted episode, pays 35% of that score
for each episode outside the original selection and costs eight points per
grab. It must earn more than zero. An episode assigned to an earlier pick
can never become an extra, so a release's rate can only fall. That makes a
heap with lazy rescoring cheap enough to run on every batch of results.

## When a pack needs a second look

Taking a high-rate single can leave too few fills for a season pack to
pay for its extras. The rest of the season may then be unreachable.
A replacement plan must retain every greedy fill and at least the greedy
plan's total value. Maximizing coverage alone could trade a strong single
for a barely profitable double. Within those limits, prefer more episodes,
then fewer grabs, then higher total value.

Only small selections with competing packs get this comparison. Ten
distinct wanted episodes bound the search to 1,024 covered sets. At most
32 distinct choices compete at each step after grouping variants. Larger
searches keep the heap plan because the browser runs this on the UI thread.

For a given covered set, every release already used has no new fills left.
That makes two paths to the same set interchangeable for future picks.
Searching by grab count lets us discard a path once another reaches the
same set with at least its value in no more grabs. This depends on distinct
release keys and set coverage. Inputs with conflicting keys or repeated
wanted IDs inside a release keep the heap's assignment rules.

## Release names and episode eligibility

A single title reader supplies search, RSS and submission. The learned
models qualify ambiguous language, numeric roles and tag boundaries.
Explicit coordinates come from the release itself. Separate episode sets
for each season, exceptions and anime numbering stay available to the
file matcher. A caption model may explain a phrase following a coordinate.
It cannot invent a number or clear a conflict elsewhere in the name.

RSS discovery can use partial information to request updated metadata.
Automatic selection requires all named coordinates to resolve, and a
whole-series claim needs a complete episode list. The interactive planner
checks the entire release against the original selection before ranking.
This keeps a profitable pack from adding an unrequested season. Individual
picks may share requested episodes. The native importer can skip files
already queued or outside a background monitoring assignment.

Submission reads the original name and resolves the real IDs again because
a cached preview can outlive the metadata it used. Manual whole-release
grabs and explicit Force remain distinct from automatic selection. An
advertised scope cannot prove what files the publisher included.
