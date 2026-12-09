package wopi

import (
	"context"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
)

const discoveryPath = "/hosting/discovery"

var (
	actionPlaceholder = regexp.MustCompile(`<[^<>]*>`)
	format            = regexp.MustCompile(`^[a-z0-9]{1,12}$`)
)

type discovery struct {
	origin     string
	actions    map[string]*url.URL
	extensions []string
}

func localOrigin(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("WOPI requires a loopback HTTP(S) origin")
	}
	ip, ipErr := netip.ParseAddr(u.Hostname())
	if ipErr != nil || !ip.IsLoopback() {
		return nil, errors.New("WOPI origin must use a loopback IP address")
	}
	u.Path = ""
	return u, nil
}

func discover(ctx context.Context, raw string) (discovery, error) {
	origin, err := localOrigin(raw)
	if err != nil {
		return discovery{}, err
	}
	tr := &http.Transport{}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return errors.New("WOPI discovery redirect refused")
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin.String()+discoveryPath, nil)
	if err != nil {
		return discovery{}, err
	}
	res, err := client.Do(req)
	if err != nil {
		return discovery{}, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return discovery{}, errors.New("WOPI editor discovery unavailable")
	}
	var data struct {
		XMLName xml.Name `xml:"wopi-discovery"`
		Zones   []struct {
			Actions []struct {
				Name string `xml:"name,attr"`
				Ext  string `xml:"ext,attr"`
				URL  string `xml:"urlsrc,attr"`
			} `xml:"app>action"`
		} `xml:"net-zone"`
	}
	const limit = 1 << 20
	body, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil || len(body) > limit {
		return discovery{}, errors.New("WOPI discovery response unavailable")
	}
	if err := xml.Unmarshal(body, &data); err != nil {
		return discovery{}, err
	}
	d := discovery{origin: origin.String(), actions: make(map[string]*url.URL)}
	for _, zone := range data.Zones {
		for _, action := range zone.Actions {
			if !format.MatchString(action.Ext) || (action.Name != "edit" && action.Name != "view") {
				continue
			}
			u, err := url.Parse(actionPlaceholder.ReplaceAllString(action.URL, ""))
			if err != nil || u.Scheme != origin.Scheme || u.Host != origin.Host || u.Path == "" ||
				u.User != nil || u.Fragment != "" {
				continue
			}
			d.actions[action.Ext+":"+action.Name] = u
			if !slices.Contains(d.extensions, action.Ext) {
				d.extensions = append(d.extensions, action.Ext)
			}
		}
	}
	if len(d.extensions) == 0 {
		return discovery{}, errors.New("WOPI discovery advertised no usable local actions")
	}
	slices.Sort(d.extensions)
	return d, nil
}

func (d discovery) action(name string, write bool, source string) (string, bool) {
	mode := "view"
	if write {
		mode = "edit"
	}
	ext := strings.ToLower(strings.TrimPrefix(path.Ext(name), "."))
	advertised := d.actions[ext+":"+mode]
	if advertised == nil {
		return "", false
	}
	action := *advertised
	query := action.Query()
	query.Set("WOPISrc", source)
	action.RawQuery = query.Encode()
	return action.String(), true
}
