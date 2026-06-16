package brilliantcs

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/html"
)

func newTestClient() *Client {
	return NewClient(0, 5*time.Second)
}

func mustParseHTML(body string) *html.Node {
	doc, err := html.Parse(strings.NewReader(body))
	if err != nil {
		panic(err)
	}
	return doc
}

func TestGet_sendsUserAgent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") == "" {
			t.Error("request carried no User-Agent")
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	c := newTestClient()
	body, err := c.get(context.Background(), srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != "ok" {
		t.Errorf("body = %q, want ok", body)
	}
}

func TestGet_404returnsErrNotFound(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	c := newTestClient()
	_, err := c.get(context.Background(), srv.URL)
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("err = %v, want ErrNotFound", err)
	}
}

func TestGet_retryOn503(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if hits < 2 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	c := newTestClient()
	c.retries = 3
	body, err := c.get(context.Background(), srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != "ok" {
		t.Errorf("body = %q", body)
	}
}

func TestIsCSSlug_cs(t *testing.T) {
	cases := []struct {
		slug string
		want bool
	}{
		{"computer-science-fundamentals", true},
		{"algorithms", true},
		{"python-programming-puzzles", true},
		{"logic", true},
		{"algebra-fundamentals", false},
		{"physics-of-the-everyday", false},
	}
	for _, tc := range cases {
		got := IsCSSlug(tc.slug)
		if got != tc.want {
			t.Errorf("IsCSSlug(%q) = %v, want %v", tc.slug, got, tc.want)
		}
	}
}

func TestFetchCourses_csFilter(t *testing.T) {
	body := `<!DOCTYPE html><html><body>
<a href="/courses/computer-science-fundamentals/">CS Fundamentals</a>
<a href="/courses/algorithms/">Algorithms</a>
<a href="/courses/algebra-fundamentals/">Algebra</a>
<a href="/courses/logic/">Logic</a>
<a href="/courses/physics/">Physics</a>
</body></html>`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	rawBody, err := newTestClient().get(context.Background(), srv.URL)
	if err != nil {
		t.Fatal(err)
	}

	doc := mustParseHTML(string(rawBody))
	seen := map[string]bool{}
	var courses []Course
	for _, href := range findAllHrefContaining(doc, "/courses/") {
		if href == "/courses/" {
			continue
		}
		slug := courseSlugFromHref(href)
		if slug == "" || seen[slug] || !IsCSSlug(slug) {
			continue
		}
		seen[slug] = true
		courses = append(courses, Course{Slug: slug})
	}
	// CS courses: computer, algorithms, logic (not algebra, physics)
	if len(courses) != 3 {
		var slugs []string
		for _, c := range courses {
			slugs = append(slugs, c.Slug)
		}
		t.Errorf("expected 3 CS courses, got %d: %v", len(courses), slugs)
	}
}

func TestFetchWikiLinks_csTopics(t *testing.T) {
	body := `<!DOCTYPE html><html><body>
<a href="/wiki/binary-search/">Binary Search</a>
<a href="/wiki/sorting-algorithms/">Sorting</a>
<a href="/wiki/graph-theory/">Graph Theory</a>
</body></html>`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	c := newTestClient()
	links, err := c.FetchWikiLinks(context.Background(), srv.URL+"/wiki/algorithms/")
	if err != nil {
		t.Fatal(err)
	}
	if len(links) < 3 {
		t.Errorf("expected at least 3 wiki links, got %d: %v", len(links), links)
	}
}

func TestFetchArticle_parsesTitle(t *testing.T) {
	body := `<!DOCTYPE html><html><head>
<meta property="og:title" content="Binary Search"/>
</head><body>
<h1>Binary Search</h1>
<main><p>Binary search is an efficient algorithm.</p>
<a href="/wiki/sorting/">Sorting</a>
</main>
</body></html>`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	rawBody, err := newTestClient().get(context.Background(), srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	doc := mustParseHTML(string(rawBody))
	title := findText(doc, "h1")
	if title != "Binary Search" {
		t.Errorf("title = %q, want 'Binary Search'", title)
	}
}

func TestSearch_ranksByScore(t *testing.T) {
	results := []SearchResult{
		{Type: "article", Slug: "sorting", Title: "Sorting Algorithms", Score: 1},
		{Type: "course", Slug: "algorithms", Title: "Algorithms", Score: 4},
		{Type: "article", Slug: "binary-search", Title: "Binary Search Algorithm", Score: 2},
	}
	sortByScore(results)
	if results[0].Slug != "algorithms" {
		t.Errorf("first result should be algorithms (score 4), got %s", results[0].Slug)
	}
	if results[1].Slug != "binary-search" {
		t.Errorf("second result should be binary-search (score 2), got %s", results[1].Slug)
	}
}

func TestScoreMatch_titleBias(t *testing.T) {
	words := []string{"algorithm"}
	score1 := scoreMatch(words, "Algorithms", "")
	score2 := scoreMatch(words, "Introduction", "covers many algorithms")
	if score1 <= score2 {
		t.Errorf("title match (%d) should beat body-only match (%d)", score1, score2)
	}
}

func TestWikiSlugFromHref(t *testing.T) {
	cases := []struct{ href, want string }{
		{"/wiki/binary-search/", "binary-search"},
		{"https://brilliant.org/wiki/logic/", "logic"},
		{"/wiki/", ""},
		{"/courses/cs/", ""},
	}
	for _, tc := range cases {
		got := wikiSlugFromHref(tc.href)
		if got != tc.want {
			t.Errorf("wikiSlugFromHref(%q) = %q, want %q", tc.href, got, tc.want)
		}
	}
}

func TestCourseSlugFromHref(t *testing.T) {
	cases := []struct{ href, want string }{
		{"/courses/computer-science-fundamentals/", "computer-science-fundamentals"},
		{"https://brilliant.org/courses/logic/", "logic"},
		{"/courses/", ""},
	}
	for _, tc := range cases {
		got := courseSlugFromHref(tc.href)
		if got != tc.want {
			t.Errorf("courseSlugFromHref(%q) = %q, want %q", tc.href, got, tc.want)
		}
	}
}

func TestTitleCaseSlug(t *testing.T) {
	cases := []struct{ slug, want string }{
		{"computer-science-fundamentals", "Computer Science Fundamentals"},
		{"algorithms", "Algorithms"},
		{"binary-search", "Binary Search"},
	}
	for _, tc := range cases {
		got := titleCaseSlug(tc.slug)
		if got != tc.want {
			t.Errorf("titleCaseSlug(%q) = %q, want %q", tc.slug, got, tc.want)
		}
	}
}

func TestDomainInfo(t *testing.T) {
	info := Domain{}.Info()
	if info.Scheme != "brilliantcs" {
		t.Errorf("Scheme = %q, want brilliantcs", info.Scheme)
	}
	if info.Identity.Binary != "bcs" {
		t.Errorf("Binary = %q, want bcs", info.Identity.Binary)
	}
	if len(CSTopics) < 3 {
		t.Errorf("expected at least 3 CS topics, got %d", len(CSTopics))
	}
}
