// Package brilliantcs provides the kit Domain for brilliantcs-cli (binary: bcs).
package brilliantcs

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/tamnd/any-cli/kit"
	"github.com/tamnd/any-cli/kit/errs"
)

func init() { kit.Register(Domain{}) }

// Domain is the brilliant.org CS driver.
type Domain struct{}

// Info describes the scheme, hostnames, and binary identity.
func (Domain) Info() kit.DomainInfo {
	return kit.DomainInfo{
		Scheme:  "brilliantcs",
		Aliases: []string{"bcs"},
		Hosts:   []string{Host},
		Identity: kit.Identity{
			Binary: "bcs",
			Short:  "Browse Brilliant.org computer science courses and wiki",
			Long: `bcs browses Brilliant.org CS courses and wiki articles.

It fetches publicly visible course metadata and CS wiki articles from
brilliant.org over HTTPS. No API key required; interactive lessons
require a Brilliant subscription.

Quick start:
  bcs courses                         list CS courses
  bcs courses --category algorithms   filter by category
  bcs course computer-science-fundamentals  course detail
  bcs wiki                            list CS wiki articles
  bcs article binary-search           article detail
  bcs search algorithms               search across CS content`,
			Site: Host,
			Repo: "https://github.com/tamnd/brilliantcs-cli",
		},
	}
}

// Register installs operations onto app.
func (Domain) Register(app *kit.App) {
	app.SetClient(newClient)

	kit.Handle(app, kit.OpMeta{
		Name:    "courses",
		Group:   "courses",
		Summary: "List CS courses on brilliant.org",
		Args:    []kit.Arg{{Name: "category", Help: "filter by category keyword", Optional: true}},
	}, listCourses)

	kit.Handle(app, kit.OpMeta{
		Name:    "course",
		Group:   "courses",
		Summary: "Show details for one CS course",
		Single:  true,
		Args:    []kit.Arg{{Name: "slug", Help: "course slug, e.g. computer-science-fundamentals"}},
	}, getCourse)

	kit.Handle(app, kit.OpMeta{
		Name:    "wiki",
		Group:   "articles",
		Summary: "List CS wiki articles",
		Args:    []kit.Arg{{Name: "topic", Help: "CS topic: computer-science|logic|algorithms|combinatorics", Optional: true}},
	}, listWiki)

	kit.Handle(app, kit.OpMeta{
		Name:    "article",
		Group:   "articles",
		Summary: "Fetch a CS wiki article by slug",
		Single:  true,
		Args:    []kit.Arg{{Name: "slug", Help: "wiki article slug, e.g. binary-search"}},
	}, getArticle)

	kit.Handle(app, kit.OpMeta{
		Name:    "search",
		Group:   "discover",
		Summary: "Search CS courses and wiki articles",
		Args:    []kit.Arg{{Name: "query", Help: "search query"}},
	}, searchContent)
}

func newClient(_ context.Context, cfg kit.Config) (any, error) {
	delay := DefaultDelay
	if cfg.Rate > 0 {
		delay = cfg.Rate
	}
	timeout := 30 * time.Second
	if cfg.Timeout > 0 {
		timeout = cfg.Timeout
	}
	c := NewClient(delay, timeout)
	if cfg.UserAgent != "" {
		c.userAgent = cfg.UserAgent
	}
	if cfg.Retries > 0 {
		c.retries = cfg.Retries
	}
	return c, nil
}

// --- input types ---

type coursesIn struct {
	Category string  `kit:"arg" help:"filter by category keyword (algorithms, logic, programming, ...)"`
	Limit    int     `kit:"flag,inherit" help:"max courses to return"`
	Client   *Client `kit:"inject"`
}

type courseIn struct {
	Slug   string  `kit:"arg" help:"course slug, e.g. computer-science-fundamentals"`
	Client *Client `kit:"inject"`
}

type wikiIn struct {
	Topic  string  `kit:"arg" help:"CS topic: computer-science|logic|algorithms|combinatorics"`
	Limit  int     `kit:"flag,inherit" help:"max articles to return"`
	Client *Client `kit:"inject"`
}

type articleIn struct {
	Slug   string  `kit:"arg" help:"wiki article slug, e.g. binary-search"`
	Client *Client `kit:"inject"`
}

type searchIn struct {
	Query  string  `kit:"arg" help:"search query terms"`
	Limit  int     `kit:"flag,inherit" help:"max results to return"`
	Client *Client `kit:"inject"`
}

// --- handlers ---

func listCourses(ctx context.Context, in coursesIn, emit func(*Course) error) error {
	limit := in.Limit
	if limit <= 0 {
		limit = 20
	}
	courses, err := in.Client.FetchCourses(ctx)
	if err != nil {
		return mapErr(err)
	}
	count := 0
	for i := range courses {
		if count >= limit {
			break
		}
		c := &courses[i]
		if in.Category != "" {
			kw := strings.ToLower(in.Category)
			if !strings.Contains(strings.ToLower(c.Category), kw) &&
				!strings.Contains(strings.ToLower(c.Title), kw) &&
				!strings.Contains(strings.ToLower(c.Slug), kw) {
				continue
			}
		}
		if err := emit(c); err != nil {
			return err
		}
		count++
	}
	return nil
}

func getCourse(ctx context.Context, in courseIn, emit func(*Course) error) error {
	if in.Slug == "" {
		return errs.Usage("slug is required")
	}
	c, err := in.Client.FetchCourse(ctx, in.Slug)
	if err != nil {
		return mapErr(err)
	}
	return emit(c)
}

func listWiki(ctx context.Context, in wikiIn, emit func(*Article) error) error {
	limit := in.Limit
	if limit <= 0 {
		limit = 20
	}
	topics := CSTopics
	if in.Topic != "" {
		topics = []string{in.Topic}
	}
	seen := map[string]bool{}
	count := 0
	for _, topic := range topics {
		if count >= limit {
			break
		}
		links, err := in.Client.FetchWikiLinks(ctx, WikiBase+topic+"/")
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				continue
			}
			return mapErr(err)
		}
		for _, href := range links {
			if count >= limit {
				break
			}
			slug := wikiSlugFromHref(href)
			if slug == "" || seen[slug] {
				continue
			}
			seen[slug] = true
			a := &Article{
				Slug:  slug,
				Title: titleCaseSlug(slug),
				Topic: topic,
				URL:   WikiBase + slug + "/",
			}
			if err := emit(a); err != nil {
				return err
			}
			count++
		}
	}
	return nil
}

func getArticle(ctx context.Context, in articleIn, emit func(*Article) error) error {
	if in.Slug == "" {
		return errs.Usage("slug is required")
	}
	a, err := in.Client.FetchArticle(ctx, in.Slug)
	if err != nil {
		return mapErr(err)
	}
	return emit(a)
}

func searchContent(ctx context.Context, in searchIn, emit func(*SearchResult) error) error {
	if in.Query == "" {
		return errs.Usage("query is required")
	}
	limit := in.Limit
	if limit <= 0 {
		limit = 20
	}
	results, err := in.Client.Search(ctx, in.Query)
	if err != nil {
		return mapErr(err)
	}
	count := 0
	for i := range results {
		if count >= limit {
			break
		}
		if err := emit(&results[i]); err != nil {
			return err
		}
		count++
	}
	return nil
}

// mapErr converts library errors to kit error kinds with the right exit codes.
func mapErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, ErrNotFound) {
		return errs.NotFound("%s", err.Error())
	}
	if errors.Is(err, ErrSubscriptionRequired) {
		return errs.NeedAuth("%s", err.Error())
	}
	return err
}
