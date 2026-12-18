package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	_ "golang.org/x/image/webp"
)

const (
	sourceLocal   = "local"
	sourceOMDB    = "omdb"
	sourceAniList = "anilist"

	maxResponseBytes = 10 << 20
)

var (
	errNotFound       = errors.New("not found at the source")
	errNoEnglishTitle = errors.New("no English title")
)

type Hit struct {
	Kind       string `json:"kind"`
	ExternalID string `json:"externalId"`
	Title      string `json:"title"`
	Year       int    `json:"year,omitempty"`
	CoverURL   string `json:"coverUrl,omitempty"`
	Source     string `json:"source"`
	Following  bool   `json:"following"`
}

type SearchResult struct {
	Hits        []Hit  `json:"hits"`
	RemoteError string `json:"remoteError,omitempty"`
}

type Provider interface {
	Search(ctx context.Context, query string) ([]Hit, error)
	Lookup(ctx context.Context, externalID string) (Hit, error)
}

var httpClient = &http.Client{Timeout: 10 * time.Second}

func newProviders() map[string]Provider {
	return map[string]Provider{
		kindSeries: &omdbProvider{baseURL: "https://www.omdbapi.com/", apiKey: strings.TrimSpace(os.Getenv("OMDB"))},
		kindManga:  &anilistProvider{endpoint: "https://graphql.anilist.co"},
	}
}

func getJSON(req *http.Request, out any) (status int, err error) {
	req.Header.Set("Accept", "application/json")
	resp, err := httpClient.Do(req)
	if err != nil {
		// *url.Error embeds the request URL, which carries the OMDB API key.
		var uerr *url.Error
		if errors.As(err, &uerr) {
			err = fmt.Errorf("%s %s: %w", uerr.Op, req.URL.Host, uerr.Err)
		}
		return 0, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return resp.StatusCode, err
	}
	if err := json.Unmarshal(body, out); err != nil {
		return resp.StatusCode, fmt.Errorf("decode response (HTTP %d): %w", resp.StatusCode, err)
	}
	return resp.StatusCode, nil
}

// parseYear takes the leading year of OMDB's "2011–2019" / "2019–" format.
func parseYear(s string) int {
	if len(s) < 4 {
		return 0
	}
	y, err := strconv.Atoi(s[:4])
	if err != nil {
		return 0
	}
	return y
}

// ---------- OMDB (series) ----------

type omdbProvider struct {
	baseURL string
	apiKey  string
}

type omdbItem struct {
	Title  string `json:"Title"`
	Year   string `json:"Year"`
	ImdbID string `json:"imdbID"`
	Poster string `json:"Poster"`
}

func (o *omdbProvider) get(ctx context.Context, params url.Values, out any) error {
	if o.apiKey == "" {
		return errors.New("OMDB key not configured")
	}
	params.Set("apikey", o.apiKey)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, o.baseURL+"?"+params.Encode(), nil)
	if err != nil {
		return err
	}
	_, err = getJSON(req, out)
	return err
}

func omdbHit(it omdbItem) Hit {
	h := Hit{Kind: kindSeries, ExternalID: it.ImdbID, Title: it.Title, Year: parseYear(it.Year), Source: sourceOMDB}
	if strings.HasPrefix(it.Poster, "https://") {
		h.CoverURL = it.Poster
	}
	return h
}

func (o *omdbProvider) Search(ctx context.Context, query string) ([]Hit, error) {
	var resp struct {
		Search   []omdbItem `json:"Search"`
		Response string     `json:"Response"`
		Error    string     `json:"Error"`
	}
	if err := o.get(ctx, url.Values{"s": {query}, "type": {"series"}}, &resp); err != nil {
		return nil, err
	}
	if resp.Response != "True" {
		if strings.Contains(strings.ToLower(resp.Error), "not found") {
			return nil, nil
		}
		return nil, fmt.Errorf("OMDB: %s", resp.Error)
	}
	hits := make([]Hit, 0, len(resp.Search))
	for _, it := range resp.Search {
		if imdbIDRe.MatchString(it.ImdbID) {
			hits = append(hits, omdbHit(it))
		}
	}
	return hits, nil
}

func (o *omdbProvider) Lookup(ctx context.Context, id string) (Hit, error) {
	var resp struct {
		omdbItem
		Response string `json:"Response"`
		Error    string `json:"Error"`
	}
	if err := o.get(ctx, url.Values{"i": {id}}, &resp); err != nil {
		return Hit{}, err
	}
	if resp.Response != "True" {
		e := strings.ToLower(resp.Error)
		if strings.Contains(e, "not found") || strings.Contains(e, "incorrect imdb id") {
			return Hit{}, errNotFound
		}
		return Hit{}, fmt.Errorf("OMDB: %s", resp.Error)
	}
	if resp.Title == "" {
		return Hit{}, errNotFound
	}
	resp.ImdbID = id
	return omdbHit(resp.omdbItem), nil
}

// ---------- AniList (manga) ----------

type anilistProvider struct {
	endpoint string
}

type anilistMedia struct {
	ID    int `json:"id"`
	Title struct {
		English string `json:"english"`
	} `json:"title"`
	StartDate struct {
		Year *int `json:"year"`
	} `json:"startDate"`
	CoverImage struct {
		Large string `json:"large"`
	} `json:"coverImage"`
}

func (m anilistMedia) hit() Hit {
	h := Hit{Kind: kindManga, ExternalID: strconv.Itoa(m.ID), Title: strings.TrimSpace(m.Title.English), Source: sourceAniList}
	if m.StartDate.Year != nil {
		h.Year = *m.StartDate.Year
	}
	if strings.HasPrefix(m.CoverImage.Large, "https://") {
		h.CoverURL = m.CoverImage.Large
	}
	return h
}

type anilistError struct {
	Message string `json:"message"`
	Status  int    `json:"status"`
}

func (a *anilistProvider) query(ctx context.Context, q string, vars map[string]any, data any) error {
	body, err := json.Marshal(map[string]any{"query": q, "variables": vars})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	var resp struct {
		Data   json.RawMessage `json:"data"`
		Errors []anilistError  `json:"errors"`
	}
	status, err := getJSON(req, &resp)
	if status == http.StatusTooManyRequests {
		return errors.New("AniList rate limit reached")
	}
	if err != nil {
		return err
	}
	if len(resp.Errors) > 0 {
		if resp.Errors[0].Status == http.StatusNotFound || status == http.StatusNotFound {
			return errNotFound
		}
		return fmt.Errorf("AniList: %s", resp.Errors[0].Message)
	}
	return json.Unmarshal(resp.Data, data)
}

const anilistSearchQuery = `query ($q: String) {
  Page(perPage: 10) {
    media(search: $q, type: MANGA) {
      id title { english } startDate { year } coverImage { large }
    }
  }
}`

const anilistLookupQuery = `query ($id: Int) {
  Media(id: $id, type: MANGA) {
    id title { english } startDate { year } coverImage { large }
  }
}`

func (a *anilistProvider) Search(ctx context.Context, query string) ([]Hit, error) {
	var data struct {
		Page struct {
			Media []anilistMedia `json:"media"`
		} `json:"Page"`
	}
	if err := a.query(ctx, anilistSearchQuery, map[string]any{"q": query}, &data); err != nil {
		return nil, err
	}
	hits := make([]Hit, 0, len(data.Page.Media))
	for _, m := range data.Page.Media {
		// Titles are English only; entries without one can't be added.
		if h := m.hit(); h.Title != "" {
			hits = append(hits, h)
		}
	}
	return hits, nil
}

func (a *anilistProvider) Lookup(ctx context.Context, id string) (Hit, error) {
	n, err := strconv.Atoi(id)
	if err != nil {
		return Hit{}, errNotFound
	}
	var data struct {
		Media *anilistMedia `json:"Media"`
	}
	if err := a.query(ctx, anilistLookupQuery, map[string]any{"id": n}, &data); err != nil {
		return Hit{}, err
	}
	if data.Media == nil {
		return Hit{}, errNotFound
	}
	h := data.Media.hit()
	if h.Title == "" {
		return Hit{}, errNoEnglishTitle
	}
	return h, nil
}

// ---------- covers ----------

func downloadCover(ctx context.Context, src, path string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, src, nil)
	if err != nil {
		return err
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	img, _, err := image.Decode(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return fmt.Errorf("decode: %w", err)
	}
	return saveJPEG(path, img)
}
