# Title search

Search has its own route because a poster grid needs room and people open
several titles before choosing one. Replacing the query, type and view on
one history entry lets Back restore the comparison in one step. The search
field ships with the shell so a cold shortcut can accept the first keystroke.

Library matches use the [live copy](live-sync.md). A bounded first page
keeps a broad prefix cheap to render. The catalog lookup starts after a
short pause and shares a cache across views and filters. Each reply belongs
to its query so a slow reply cannot replace a newer set of titles. An
upstream failure leaves local links usable.

Library links take precedence when discovery reports the same title.
Provider IDs also identify a movie that joined the library after a cached
lookup. Matching by name would collapse remakes and matching by TMDB number
alone would mix shows and movies. Ratings travel with the existing library
and discovery responses to avoid a detail request per poster. Synopses
stay in discovery to keep the initial library transfer small.
