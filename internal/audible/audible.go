// Package audible reads audiobooks from Audible's public catalog: what an
// author has out as an audiobook, with narrators, series and covers. It
// needs no account or key.
package audible

import (
	"context"
	"hash/fnv"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/noxaur/roarr/internal/httpx"
	"github.com/noxaur/roarr/internal/release"
)

// Base is Audible's catalog API (the US store, which lists every language).
const Base = "https://api.audible.com/1.0"

// Client is an Audible catalog client.
type Client struct{ *httpx.Client }

// New returns a client for base (Base in production).
func New(base string) *Client { return &Client{httpx.New("audible", base, nil)} }

// Person is an author or narrator credit.
type Person struct {
	ASIN string `json:"asin"`
	Name string `json:"name"`
}

// Product is one audiobook edition.
type Product struct {
	ASIN        string            `json:"asin"`
	Title       string            `json:"title"`
	Authors     []Person          `json:"authors"`
	Narrators   []Person          `json:"narrators"`
	ReleaseDate string            `json:"release_date"`
	Language    string            `json:"language"`
	FormatType  string            `json:"format_type"`  // unabridged, abridged, original_recording
	ContentType string            `json:"content_type"` // Product; Podcast and others are not books
	Minutes     int               `json:"runtime_length_min"`
	Images      map[string]string `json:"product_images"`
	Series      []struct {
		Title    string `json:"title"`
		Sequence string `json:"sequence"`
	} `json:"series"`
}

const groups = "contributors,series,product_attrs,product_desc,media"

// pageSize is the catalog's largest page; maxPages bounds one author's
// listing, which holds every language and edition.
const (
	pageSize = 50
	maxPages = 10
)

type page struct {
	Total    int       `json:"total_results"`
	Products []Product `json:"products"`
}

func (c *Client) page(ctx context.Context, q url.Values, n int) (page, error) {
	q = maps.Clone(q)
	q.Set("num_results", strconv.Itoa(pageSize))
	q.Set("page", strconv.Itoa(n))
	q.Set("response_groups", groups)
	var out page
	err := c.Get(ctx, "/catalog/products", q, &out)
	return out, err
}

// Search finds audiobooks by title or author, best match first.
func (c *Client) Search(ctx context.Context, q string) ([]Product, error) {
	p, err := c.page(ctx, url.Values{"keywords": {q}, "products_sort_by": {"Relevance"}}, 0)
	return p.Products, err
}

// ByAuthor lists the audiobooks credited to an author named name. The
// catalog matches the name, not the author's page, so namesakes share it.
// The pages after the first are read in parallel.
func (c *Client) ByAuthor(ctx context.Context, name string) ([]Product, error) {
	q := url.Values{"author": {name}, "products_sort_by": {"-ReleaseDate"}}
	first, err := c.page(ctx, q, 0)
	if err != nil {
		return nil, err
	}
	pages := min((first.Total+pageSize-1)/pageSize, maxPages)
	rest := make([][]Product, pages)
	errs := make([]error, pages)
	var wg sync.WaitGroup
	for i := 1; i < pages; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p, err := c.page(ctx, q, i)
			rest[i], errs[i] = p.Products, err
		}()
	}
	wg.Wait()
	out := first.Products
	for i := 1; i < pages; i++ {
		if errs[i] != nil {
			return nil, errs[i]
		}
		out = append(out, rest[i]...)
	}
	return out, nil
}

// Book is a book of an author: its editions in the languages asked for,
// as one.
type Book struct {
	ID        int
	ASIN      string
	Title     string
	Year      int
	Series    []release.InSeries
	Narrators []string
	Minutes   int
	Cover     string
	// Own is a book the author wrote alone, unabridged and not a box set:
	// what "every book" means.
	Own bool
}

// role marks a credit that is not an author: "Nenad Savic - Translator".
var role = regexp.MustCompile(`(?i)\b(translator|translated|foreword|introduction|editor|contributor|afterword|illustrator)\b`)

// Author reports whether p credits the author named name.
func (p Product) Author(name string) bool {
	n := release.Normalize(name)
	return slices.ContainsFunc(p.Authors, func(a Person) bool { return !role.MatchString(a.Name) && release.Normalize(a.Name) == n })
}

func (p Product) authors() int {
	n := 0
	for _, a := range p.Authors {
		if !role.MatchString(a.Name) {
			n++
		}
	}
	return n
}

// Year is the year of the edition, 0 when unknown.
func (p Product) Year() int {
	if len(p.ReleaseDate) < 4 {
		return 0
	}
	y, _ := strconv.Atoi(p.ReleaseDate[:4])
	return y
}

// Out reports a book on sale now: a pre-order has nothing to download
// yet, and podcasts and other products are no books.
func (p Product) Out() bool {
	return p.ContentType == "Product" && p.ReleaseDate <= time.Now().Format("2006-01-02")
}

// Cover is the edition's cover, 500 px square.
func (p Product) Cover() string { return p.Images["500"] }

// InLanguage reports whether p is in one of langs ("English"); English
// when langs is empty.
func (p Product) InLanguage(langs []string) bool {
	return slices.ContainsFunc(release.BookLanguages(langs), func(l string) bool { return strings.EqualFold(l, p.Language) })
}

var boxSet = regexp.MustCompile(`(?i)\b(box(ed)? set|books \d|collection|omnibus)\b`)

// Books folds the editions credited to author in langs into books, oldest
// first. Editions of one book share its name; the unabridged and earliest
// one stands for it.
func Books(ps []Product, author string, langs []string) []Book {
	byTitle := map[string]int{}
	var best []Product
	for _, p := range ps {
		if !p.Out() || !p.Author(author) || !p.InLanguage(langs) || p.Title == "" {
			continue
		}
		key := release.Normalize(p.Title)
		if i, ok := byTitle[key]; !ok {
			byTitle[key] = len(best)
			best = append(best, p)
		} else if better(p, best[i]) {
			best[i] = p
		}
	}
	slices.SortStableFunc(best, func(p, q Product) int {
		if p.ReleaseDate == "" || q.ReleaseDate == "" {
			return len(q.ReleaseDate) - len(p.ReleaseDate) // undated last
		}
		return strings.Compare(p.ReleaseDate, q.ReleaseDate)
	})
	out := make([]Book, 0, len(best))
	for _, p := range best {
		b := Book{ID: BookID(p.Title), ASIN: p.ASIN, Title: p.Title, Year: p.Year(), Minutes: p.Minutes, Cover: p.Cover()}
		for _, n := range p.Narrators {
			b.Narrators = append(b.Narrators, n.Name)
		}
		box := boxSet.MatchString(p.Title)
		for _, s := range p.Series {
			b.Series = append(b.Series, release.InSeries{Name: s.Title, Seq: s.Sequence})
			box = box || strings.Contains(s.Sequence, "-")
		}
		b.Own = p.authors() == 1 && p.FormatType != "abridged" && !box
		out = append(out, b)
	}
	return out
}

// better reports whether edition p should stand for its book over q:
// unabridged first, then the earliest.
func better(p, q Product) bool {
	if pa, qa := p.FormatType == "abridged", q.FormatType == "abridged"; pa != qa {
		return qa
	}
	return p.ReleaseDate != "" && (q.ReleaseDate == "" || p.ReleaseDate < q.ReleaseDate)
}

// BookID is the number roarr gives a book: the hash of its name, so a new
// edition standing for it keeps its id and its files.
func BookID(title string) int {
	h := fnv.New32a()
	_, _ = h.Write([]byte(release.Normalize(title)))
	return int(h.Sum32()&0x7fffffff) | 1
}
