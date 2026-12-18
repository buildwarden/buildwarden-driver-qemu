package main

import (
	"encoding/json"
	"net/url"
	"strings"
)

// ledgerRecord is one record of warden inspect --json's output.
type ledgerRecord struct {
	Type      string         `json:"type"`
	Signature string         `json:"signature"`
	OpenSig   string         `json:"open_sig"`
	Metadata  map[string]any `json:"metadata"`
}

// unrecorded lists case 1's checks cs that the ledger records as channels of
// their own and that inspect, warden inspect --json's output, does not: an
// open record of the fetch's method and URL, its scheme included, and a close
// record of that channel.
func unrecorded(cs []check, inspect string) []string {
	var doc struct {
		Records []ledgerRecord `json:"records"`
	}
	if start := strings.Index(inspect, "{"); start >= 0 {
		_ = json.Unmarshal([]byte(inspect[start:]), &doc)
	}
	var missing []string
	for _, c := range cs {
		if c.recorded && !recordsFetch(doc.Records, "GET", c.t.Addr) {
			missing = append(missing, c.t.ID+" ("+c.t.Addr+")")
		}
	}
	return missing
}

// recordsFetch: an open record of method and rawURL, and a close record of
// its channel.
func recordsFetch(recs []ledgerRecord, method, rawURL string) bool {
	for _, o := range recs {
		if o.Type != "open" || o.Metadata["method"] != method {
			continue
		}
		if u, _ := o.Metadata["url"].(string); !sameURL(u, rawURL) {
			continue
		}
		for _, c := range recs {
			if c.Type == "close" && c.OpenSig == o.Signature {
				return true
			}
		}
	}
	return false
}

// sameURL: the same scheme, host and path, an empty path being "/".
func sameURL(a, b string) bool {
	ua, errA := url.Parse(a)
	ub, errB := url.Parse(b)
	if errA != nil || errB != nil {
		return false
	}
	p := func(u *url.URL) string {
		if u.Path == "" {
			return "/"
		}
		return u.Path
	}
	return ua.Scheme == ub.Scheme && strings.EqualFold(ua.Host, ub.Host) && p(ua) == p(ub)
}
