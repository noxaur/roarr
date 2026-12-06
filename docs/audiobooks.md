# Audiobooks

roarr gets audiobooks with `AUDIOBOOK_ROOT` set (roarr chooses one, see
[music.md](music.md#library-folders)): search an author or a book,
pick books, **Get**. They are roarr's own library in either `IMPORT_MODE`:
Readarr, the *arr for books, is retired, so nothing else could keep them.
Audiobooks reuse music's model and code (see [music.md](music.md)); this doc
records what differs and why.

## Model

| Music | Audiobooks | Why |
|---|---|---|
| Artist | Author | The page, the folder, the library entry. |
| Album | Book | What a release covers and the planner fills. |
| Discography | Series pack ("Mistborn 1-3"), box set | The cheap way to cover many books. |

`media.Kind.ByCreator()` marks both kinds; every place that treated music
as "a creator with works" asks it, and only metadata, matching, scoring and
folder names differ by kind. A book's id is the hash of its normalized
title (`audible.BookID`), not of an ASIN: a new edition that stands for the
book keeps the id, and with it the book's files.

## Metadata

Audible's public catalog API (the US store, which lists every language).
It needs no key, is what Audiobookshelf matches against, and has what a
book page needs: narrators, series with numbers, length, covers.
Open Library was rejected: it lists printed works, so most of an author's
list would be books with no audiobook, and it has no narrators or series.

- The catalog lists books by author name, not by author page, so an
  author's library id (`MBID`) is its name as Audible spells it. Namesakes
  share a page; the alternative, an author lookup by ASIN, needs a third
  service (Audnexus).
- One author is up to ten pages of 50, read in parallel after the first
  (about a second for 200 editions).
- Editions fold into one book by title: the unabridged and earliest stands
  for it. Only editions in the user's languages (`Prefs.Languages`, English
  when empty) are kept; otherwise translations bury the list. After a
  language change, a book of the old languages stays only while it has
  files or was asked for.
- A book is in several series at once ("Wax and Wayne" 1 is "The Mistborn
  Saga" 4), so every series is kept.
- A search by a book's title opens its author with that book ticked:
  authors are the page, books what is ticked on it.
- "Every book" is the author's own books: written alone, unabridged, not a
  box set. The page lists those, and the rest (co-written, abridged,
  collections) behind one "Show N more" line: 66 of Brandon Sanderson's 87.
  A filter or sort control was rejected; the folded list needs no choice.
- Pre-orders (a release date after today) are left out: there is nothing
  to download yet, and one would be the page's "Latest".

## Search

Prowlarr categories 3030 (Audio/Audiobook), 3000 (Audio), 7000 (Books)
and 8000 (Other), asked of every indexer that carries one of those groups.
Public trackers file most audiobooks under Other or Books, next to ebooks:
on a real homelab with LimeTorrents and Nyaa, Audio alone found one of 38
releases. Ebooks are rejected by name (EPUB, AZW3, MOBI, PDF, E-Book), unless
the name also says audiobook ("[Audiobook + EPUB]"). Per indexer:
the author's name, and each selected book (at most three), with
`{Author:}{Title:}` book search where the indexer has it. When no indexer
carries any of these, the search says so instead of finding nothing.

Audiobook names put the author and title in any order ("Author - Title",
"Title by Author", "Series 01 - Title"), so the name is not parsed into
fields. `Artist.BooksIn` looks for the author's books in it instead:

| Rule | Why |
|---|---|
| A title counts as words of the name; one inside a longer title or a series name counts once ("Dune" in "Dune Messiah", "Dune Chronicles 1-3"). | Short titles are words of longer ones. |
| A title of one short word ("It") counts only when it is the whole name besides the author. | "it" is in many names. |
| A series name followed by numbers covers those books ("Mistborn 1-3", "Books 2 to 3"); with "complete", "collection", "omnibus" or "box set" all of it; "trilogy" 1-3. Only whole numbers: a novella 2.5 is not in "1-3". | How packs are named. |
| A series is also found without "The" and a trailing "Saga", "Series", "Chronicles". | Audible's "The Mistborn Saga" is "Mistborn" in release names. |
| A series name followed by a number is that book, even when a book has the series' name ("Dune 02" is Dune Messiah, not Dune). A decimal is one number ("3.5", not 3 to 5). | Audible names some series after their first book. |
| A leading article may come last ("Martian The"). | File-name sorting, as LimeTorrents names. |
| The author must be named (`AuthorIn`), as "First Last", "Last, First" or with initials joined ("JRR"). | Book titles are not unique. |

Scoring (`release.ScoreAudiobook`): one M4B with chapters first, then
MP3/AAC by bitrate, FLAC below (the same voice at many times the size).
Abridged releases, one part of a book ("(1 of 5)", "[Part 2/3]": it would
fill or replace the whole book), releases under 0.12 MB a minute of the
book's length (16 kbps speech, below any real encode: a 16-hour book in
43 MB is an excerpt; 10 MB a book when the length is unknown) and
releases tagged in brackets with only other languages ("[German M4B]") are
rejected; with no languages set, English, as in the catalog. Only bracketed tags count: words of a title ("The French
Lieutenant's Woman") are no language tag. Usenet is rejected, as for music.

## Import

`AUDIOBOOK_ROOT/Author/Title (Year)/<path below the book folder>`, by
music's rules: a file belongs to the book its nearest folder names, else
to the release's one book; a book is imported once all its files are done,
and a better release replaces the whole book. A folder that names several
books ("Mistborn 1-3") names none. Series folders
(`Author/Series/Book 1 - Title`) were left out: a series from metadata can
change and would move the folder, and Audiobookshelf finds the series from
Audible anyway.

## Not yet

- **Authors with very many editions.** Only the first 500 editions are
  read; an author like Agatha Christie, with hundreds of recordings, may
  miss books past them.
- **Monitoring.** As for music: nothing watches an author for new books.
- **Ebooks.** Only audio.
