// Package brilliantcs is the library behind the bcs command line:
// the HTTP client, request shaping, and typed data models for the CS-focused
// subset of brilliant.org. It targets CS courses, CS wiki articles, and
// provides a cross-type search over those surfaces.
//
// All content is fetched without authentication. Interactive lessons require
// a Brilliant subscription; this package only reads public metadata.
package brilliantcs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/html"
)

// DefaultUserAgent identifies the client to brilliant.org.
const DefaultUserAgent = "bcs/dev (+https://github.com/tamnd/brilliantcs-cli)"

// Host is the site this client talks to.
const Host = "brilliant.org"

// BaseURL is the root every request is built from.
const BaseURL = "https://" + Host

// CoursesURL is the courses listing page.
const CoursesURL = BaseURL + "/courses/"

// WikiBase is the wiki root path.
const WikiBase = BaseURL + "/wiki/"

// DefaultDelay is the minimum gap between requests.
const DefaultDelay = 500 * time.Millisecond

// ErrNotFound is returned when the page does not exist (HTTP 404).
var ErrNotFound = errors.New("not found")

// ErrSubscriptionRequired is returned when content requires a Brilliant subscription.
var ErrSubscriptionRequired = errors.New("this content requires a Brilliant subscription (https://brilliant.org/premium)")

// CSKeywords is the set of slug keywords that identify CS-related courses.
var CSKeywords = []string{
	"computer", "algorithm", "data-structure", "logic", "programming",
	"python", "artificial-intelligence", "machine-learning", "crypto",
	"memory", "network", "software", "coding", "binary", "boolean",
	"recursion", "sorting", "graph", "tree",
}

// CSTopics is the set of wiki topic slugs for CS content.
var CSTopics = []string{
	"computer-science",
	"logic",
	"algorithms",
	"combinatorics",
}

// Course is one course card from the courses listing or detail page.
type Course struct {
	Slug                 string `json:"slug"`
	Title                string `json:"title"`
	Description          string `json:"description"`
	Category             string `json:"category"`
	URL                  string `json:"url"`
	RequiresSubscription bool   `json:"requires_subscription"`
}

// Article is one wiki article entry.
type Article struct {
	Slug        string   `json:"slug"`
	Title       string   `json:"title"`
	Topic       string   `json:"topic"`
	Difficulty  string   `json:"difficulty"`
	URL         string   `json:"url"`
	Related     []string `json:"related,omitempty"`
	ContentSnip string   `json:"content_snippet,omitempty"`
}

// SearchResult is a mixed course/article result from the search command.
type SearchResult struct {
	Type  string `json:"type"`
	Slug  string `json:"slug"`
	Title string `json:"title"`
	URL   string `json:"url"`
	Score int    `json:"score"`
}

// Client talks to brilliant.org over HTTP with rate limiting and retries.
type Client struct {
	http      *http.Client
	userAgent string
	delay     time.Duration
	retries   int
	mu        sync.Mutex
	last      time.Time
}

// NewClient returns a Client with the given delay and timeout.
func NewClient(delay time.Duration, timeout time.Duration) *Client {
	if delay <= 0 {
		delay = DefaultDelay
	}
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	return &Client{
		http:      &http.Client{Timeout: timeout},
		userAgent: DefaultUserAgent,
		delay:     delay,
		retries:   3,
	}
}

// get fetches a URL and returns the body.
func (c *Client) get(ctx context.Context, rawURL string) ([]byte, error) {
	var lastErr error
	for attempt := 0; attempt <= c.retries; attempt++ {
		if attempt > 0 {
			wait := time.Duration(attempt) * 500 * time.Millisecond
			if wait > 5*time.Second {
				wait = 5 * time.Second
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(wait):
			}
		}
		body, retry, err := c.do(ctx, rawURL)
		if err == nil {
			return body, nil
		}
		lastErr = err
		if !retry {
			return nil, err
		}
	}
	return nil, fmt.Errorf("get %s: %w", rawURL, lastErr)
}

func (c *Client) do(ctx context.Context, rawURL string) ([]byte, bool, error) {
	c.mu.Lock()
	if wait := c.delay - time.Since(c.last); wait > 0 {
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, false, ctx.Err()
		case <-time.After(wait):
		}
		c.mu.Lock()
	}
	c.last = time.Now()
	c.mu.Unlock()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, false, err
	}
	req.Header.Set("User-Agent", c.userAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,*/*;q=0.9")
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, true, err
	}
	defer func() { _ = resp.Body.Close() }()

	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return nil, false, ErrNotFound
	case http.StatusForbidden:
		return nil, false, ErrSubscriptionRequired
	case http.StatusTooManyRequests:
		return nil, true, fmt.Errorf("http 429")
	default:
		if resp.StatusCode >= 500 {
			return nil, true, fmt.Errorf("http %d", resp.StatusCode)
		}
		return nil, false, fmt.Errorf("http %d", resp.StatusCode)
	}

	b, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, true, err
	}
	return b, false, nil
}

// IsCSSlug reports whether a slug is CS-related.
func IsCSSlug(slug string) bool {
	lower := strings.ToLower(slug)
	for _, kw := range CSKeywords {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

// FetchCourses fetches the courses listing and returns only CS-related courses.
func (c *Client) FetchCourses(ctx context.Context) ([]Course, error) {
	body, err := c.get(ctx, CoursesURL)
	if err != nil {
		return nil, err
	}
	doc, err := html.Parse(strings.NewReader(string(body)))
	if err != nil {
		return nil, fmt.Errorf("parse courses: %w", err)
	}
	seen := map[string]bool{}
	var courses []Course
	for _, href := range findAllHrefContaining(doc, "/courses/") {
		slug := courseSlugFromHref(href)
		if slug == "" || seen[slug] {
			continue
		}
		seen[slug] = true
		if !IsCSSlug(slug) {
			continue
		}
		courses = append(courses, Course{
			Slug:     slug,
			Title:    titleCaseSlug(slug),
			URL:      BaseURL + "/courses/" + slug + "/",
			Category: "computer-science",
		})
	}
	return courses, nil
}

// FetchCourse fetches a single course detail page.
func (c *Client) FetchCourse(ctx context.Context, slug string) (*Course, error) {
	rawURL := BaseURL + "/courses/" + slug + "/"
	body, err := c.get(ctx, rawURL)
	if err != nil {
		return nil, err
	}
	doc, err := html.Parse(strings.NewReader(string(body)))
	if err != nil {
		return nil, fmt.Errorf("parse course %s: %w", slug, err)
	}
	course := &Course{
		Slug:     slug,
		URL:      rawURL,
		Category: "computer-science",
	}
	course.Title = findMetaProp(doc, "og:title")
	if course.Title == "" {
		course.Title = findText(doc, "h1")
	}
	if course.Title == "" {
		course.Title = titleCaseSlug(slug)
	}
	course.Description = findMetaProp(doc, "og:description")
	bodyStr := strings.ToLower(string(body))
	course.RequiresSubscription = strings.Contains(bodyStr, "subscribe") ||
		strings.Contains(bodyStr, "premium") ||
		strings.Contains(bodyStr, "start your free trial")
	return course, nil
}

// FetchWikiLinks fetches a wiki topic seed page and returns linked article URLs.
func (c *Client) FetchWikiLinks(ctx context.Context, topicURL string) ([]string, error) {
	body, err := c.get(ctx, topicURL)
	if err != nil {
		return nil, err
	}
	doc, err := html.Parse(strings.NewReader(string(body)))
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", topicURL, err)
	}
	seen := map[string]bool{topicURL: true}
	var out []string
	for _, href := range findAllHrefContaining(doc, "/wiki/") {
		if !strings.HasPrefix(href, "http") {
			href = BaseURL + href
		}
		if !strings.HasSuffix(href, "/") {
			href += "/"
		}
		if seen[href] {
			continue
		}
		seen[href] = true
		out = append(out, href)
	}
	return out, nil
}

// FetchArticle fetches and parses a wiki article by slug.
func (c *Client) FetchArticle(ctx context.Context, slug string) (*Article, error) {
	rawURL := WikiBase + slug + "/"
	body, err := c.get(ctx, rawURL)
	if err != nil {
		return nil, err
	}
	doc, err := html.Parse(strings.NewReader(string(body)))
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", rawURL, err)
	}
	a := &Article{
		Slug:  slug,
		URL:   rawURL,
		Topic: topicFromSlug(slug),
	}
	a.Title = findText(doc, "h1")
	if a.Title == "" {
		a.Title = titleCaseSlug(slug)
	}
	a.Difficulty = findClassText(doc, "difficulty")
	a.ContentSnip = extractBodyText(doc, 500)
	seen := map[string]bool{}
	for _, href := range findAllHrefContaining(doc, "/wiki/") {
		s := wikiSlugFromHref(href)
		if s == "" || s == slug || seen[s] {
			continue
		}
		seen[s] = true
		a.Related = append(a.Related, s)
	}
	return a, nil
}

// Search performs client-side search over CS courses and wiki articles.
func (c *Client) Search(ctx context.Context, query string) ([]SearchResult, error) {
	words := strings.Fields(strings.ToLower(query))
	if len(words) == 0 {
		return nil, nil
	}
	courses, err := c.FetchCourses(ctx)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	var articles []Article
	for _, topic := range CSTopics {
		links, lErr := c.FetchWikiLinks(ctx, WikiBase+topic+"/")
		if lErr != nil {
			continue
		}
		for _, href := range links {
			slug := wikiSlugFromHref(href)
			if slug == "" {
				continue
			}
			articles = append(articles, Article{
				Slug:  slug,
				Title: titleCaseSlug(slug),
				Topic: topic,
				URL:   WikiBase + slug + "/",
			})
		}
	}
	var results []SearchResult
	for _, course := range courses {
		score := scoreMatch(words, course.Title, course.Description)
		if score > 0 {
			results = append(results, SearchResult{
				Type:  "course",
				Slug:  course.Slug,
				Title: course.Title,
				URL:   course.URL,
				Score: score,
			})
		}
	}
	seenSlug := map[string]bool{}
	for _, article := range articles {
		if seenSlug[article.Slug] {
			continue
		}
		seenSlug[article.Slug] = true
		score := scoreMatch(words, article.Title, "")
		if score > 0 {
			results = append(results, SearchResult{
				Type:  "article",
				Slug:  article.Slug,
				Title: article.Title,
				URL:   article.URL,
				Score: score,
			})
		}
	}
	sortByScore(results)
	return results, nil
}

func scoreMatch(words []string, title, body string) int {
	lt := strings.ToLower(title)
	lb := strings.ToLower(body)
	score := 0
	for _, w := range words {
		if strings.Contains(lt, w) {
			score += 2
		}
		if lb != "" && strings.Contains(lb, w) {
			score++
		}
	}
	return score
}

func sortByScore(results []SearchResult) {
	for i := 1; i < len(results); i++ {
		for j := i; j > 0 && (results[j].Score > results[j-1].Score ||
			(results[j].Score == results[j-1].Score && results[j].Slug < results[j-1].Slug)); j-- {
			results[j], results[j-1] = results[j-1], results[j]
		}
	}
}

// --- HTML parsing helpers ---

func findText(n *html.Node, tagName string) string {
	var result string
	var walk func(*html.Node) bool
	walk = func(n *html.Node) bool {
		if n.Type == html.ElementNode && n.Data == tagName {
			result = strings.TrimSpace(nodeText(n))
			return true
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if walk(c) {
				return true
			}
		}
		return false
	}
	walk(n)
	return result
}

func findClassText(n *html.Node, className string) string {
	var result string
	var walk func(*html.Node) bool
	walk = func(n *html.Node) bool {
		if n.Type == html.ElementNode {
			for _, a := range n.Attr {
				if a.Key == "class" && strings.Contains(a.Val, className) {
					result = strings.TrimSpace(nodeText(n))
					return true
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if walk(c) {
				return true
			}
		}
		return false
	}
	walk(n)
	return result
}

func findMetaProp(n *html.Node, prop string) string {
	var result string
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "meta" {
			var isProp, content bool
			var val string
			for _, a := range n.Attr {
				if (a.Key == "property" || a.Key == "name") && a.Val == prop {
					isProp = true
				}
				if a.Key == "content" {
					content = true
					val = a.Val
				}
			}
			if isProp && content {
				result = val
				return
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return result
}

func findAllHrefContaining(n *html.Node, substr string) []string {
	var out []string
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "a" {
			for _, a := range n.Attr {
				if a.Key == "href" && strings.Contains(a.Val, substr) {
					out = append(out, a.Val)
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return out
}

func nodeText(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return b.String()
}

func extractBodyText(n *html.Node, maxLen int) string {
	for _, tag := range []string{"main", "article"} {
		var found *html.Node
		var walk func(*html.Node) bool
		walk = func(n *html.Node) bool {
			if n.Type == html.ElementNode && n.Data == tag {
				found = n
				return true
			}
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				if walk(c) {
					return true
				}
			}
			return false
		}
		walk(n)
		if found != nil {
			text := strings.Join(strings.Fields(nodeText(found)), " ")
			if len(text) > maxLen {
				return text[:maxLen]
			}
			return text
		}
	}
	return ""
}

func wikiSlugFromHref(href string) string {
	if !strings.Contains(href, "/wiki/") {
		return ""
	}
	if strings.HasPrefix(href, "http") {
		parts := strings.SplitN(href, "/wiki/", 2)
		if len(parts) < 2 {
			return ""
		}
		href = parts[1]
	} else {
		href = strings.TrimPrefix(href, "/wiki/")
	}
	slug := strings.Trim(href, "/")
	if idx := strings.IndexByte(slug, '/'); idx >= 0 {
		slug = slug[:idx]
	}
	if idx := strings.IndexByte(slug, '?'); idx >= 0 {
		slug = slug[:idx]
	}
	if idx := strings.IndexByte(slug, '#'); idx >= 0 {
		slug = slug[:idx]
	}
	return slug
}

func courseSlugFromHref(href string) string {
	if !strings.Contains(href, "/courses/") {
		return ""
	}
	if strings.HasPrefix(href, "http") {
		parts := strings.SplitN(href, "/courses/", 2)
		if len(parts) < 2 {
			return ""
		}
		href = parts[1]
	} else {
		href = strings.TrimPrefix(href, "/courses/")
	}
	slug := strings.Trim(href, "/")
	if idx := strings.IndexByte(slug, '/'); idx >= 0 {
		slug = slug[:idx]
	}
	if idx := strings.IndexByte(slug, '?'); idx >= 0 {
		slug = slug[:idx]
	}
	if idx := strings.IndexByte(slug, '#'); idx >= 0 {
		slug = slug[:idx]
	}
	return slug
}

func topicFromSlug(slug string) string {
	for _, t := range CSTopics {
		if strings.HasPrefix(slug, t) || slug == t {
			return t
		}
	}
	return "computer-science"
}

func titleCaseSlug(slug string) string {
	parts := strings.Split(slug, "-")
	for i, p := range parts {
		if len(p) > 0 {
			parts[i] = strings.ToUpper(p[:1]) + p[1:]
		}
	}
	return strings.Join(parts, " ")
}
