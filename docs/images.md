# Image publication

Building by digest keeps every moving tag out of BuildKit and prevents
implicit `latest` tags. The publisher checks both platform revisions and
copies the whole index so a stable release has exactly the binaries and
attestations tried on nightly. Rebuilding with a version string could pick
up a different base image.

The optional Intel overlay takes the executable from the chosen published
image. BuildKit can skip the Go and web builds and reuse the Debian driver
layer across app updates. Keeping the drivers local to the overlay avoids
shipping amd64-only packages to ordinary installations or introducing
another release channel. A source build still gets its executable from the
local build stage.

Builds run concurrently. Only tag changes queue behind a shared lock.
First-parent order on `main` decides which build is newer because jobs can
finish out of order. Requiring the current tip would lose a good build
when the next push fails. A rerun keeps the first index pinned to that
commit even when its build metadata changes.

Manual promotion requires the full revision pin and a forward move from
the current release. The selected build can be older than the newest
nightly. GHCR writes tags separately, so the publisher verifies each write
and tries to restore the old aliases if promotion fails. A version already
written can only be retried with the same digest.
