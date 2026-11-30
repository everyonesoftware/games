package main

import (
	"context"
	"crypto/sha256"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type coverOption struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// The order decides which option represents byte-identical regional covers.
var coverRegions = [...]coverOption{
	{"suggestion:usa", "USA"},
	{"suggestion:world", "World"},
	{"suggestion:europe", "Europe"},
	{"suggestion:japan", "Japan"},
}

func coverRegionFor(option string) (coverOption, bool) {
	for _, region := range coverRegions {
		if option == region.ID {
			return region, true
		}
	}
	return coverOption{}, false
}

func coverRequestOption(raw string) (string, bool) {
	// The old route ignored the query entirely. Only opt in for an explicit
	// option parameter, even if it has an invalid value.
	var option string
	found := false
	for part := range strings.SplitSeq(raw, "&") {
		key, value, _ := strings.Cut(part, "=")
		if name, _ := url.QueryUnescape(key); name != "option" {
			continue
		}
		if found {
			return "", false
		}
		found = true
		option, _ = url.QueryUnescape(value)
	}
	if !found {
		return "", true
	}
	_, valid := coverRegionFor(option)
	return option, valid
}

func coverSuggestionBase(g game) string {
	title := coverFilename.Replace(g.Title)
	if g.Platform == "psx" {
		title = coverDisc.ReplaceAllString(title, "")
	}
	for _, region := range coverRegions {
		suffix := " (" + region.Label + ")"
		if len(title) >= len(suffix) && strings.EqualFold(title[len(title)-len(suffix):], suffix) {
			return title[:len(title)-len(suffix)]
		}
	}
	// Unrecognized tags are not interpreted as alternate region names.
	if strings.HasSuffix(title, ")") || strings.HasSuffix(title, "]") {
		return ""
	}
	return title
}

func (s *coverStore) serveOptions(w http.ResponseWriter, r *http.Request, accounts *accountStore) {
	s.serveArtworkOptions(w, r, accounts, boxArt)
}

func (s *coverStore) serveArtworkOptions(w http.ResponseWriter, r *http.Request, accounts *accountStore, kind artworkKind) {
	g, ok := s.coverRequestGame(w, r)
	if !ok || !s.beginCoverRequest(w) {
		return
	}
	defer func() { <-s.requests }()
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()

	options := make([]coverOption, 0, len(coverRegions))
	seen := make(map[[sha256.Size]byte]struct{}, len(coverRegions))
	unavailable := false
	for _, region := range coverRegions {
		result := s.getArtwork(ctx, coverKey{game: g, option: region.ID, kind: kind})
		switch result.status {
		case http.StatusOK:
			digest := sha256.Sum256(result.png)
			if _, duplicate := seen[digest]; !duplicate {
				seen[digest] = struct{}{}
				options = append(options, region)
			}
		case http.StatusNotFound:
			continue
		default:
			unavailable = true
		}
		if unavailable {
			break
		}
	}
	if !s.coverStillCurrent(w, r, accounts, g) {
		return
	}
	// A failed probe makes the list incomplete, not a confirmed miss.
	if unavailable {
		apiFailure(w, http.StatusServiceUnavailable, "cover_unavailable")
		return
	}
	sendJSON(w, http.StatusOK, struct {
		Options []coverOption `json:"options"`
	}{options})
}
