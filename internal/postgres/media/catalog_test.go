package media_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/AtalayaLabs/OxiCloud/internal/media"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/core"
	pgmedia "github.com/AtalayaLabs/OxiCloud/internal/postgres/media"
)

func TestCatalogPostgresHTTP(t *testing.T) {
	f := start(t)
	picture, picture2, first, second := core.NewID(), core.NewID(), core.NewID(), core.NewID()
	data, err := os.ReadFile(filepath.Join(f.fixtureFiles, "tone.wav"))
	must(t, err)
	f.publish(t, picture, "photo-one.png", "image/png", pngFixture(t, 11))
	f.publish(t, picture2, "photo-two.png", "image/png", pngFixture(t, 88))
	f.publish(t, first, "track-one.wav", "audio/wav", data)
	f.publish(t, second, "track-two.wav", "audio/wav", data)
	for _, id := range []string{picture, first} {
		_, err = f.pool.Exec(t.Context(), "INSERT INTO oxi_go.grants(id,node_id,user_id,level) VALUES($1,$2,$3,1)", core.NewID(), id, f.member)
		must(t, err)
	}
	svc, err := media.New(media.Config{Authenticate: f.api.AuthenticateDownload, Pin: pgmedia.PreviewPins(f.store), Objects: f.objects, Thumbnails: true, Concurrency: 4})
	must(t, err)
	mux := http.NewServeMux()
	f.api.Register(mux, f.originals)
	media.Register(mux, svc)
	media.RegisterPhotos(mux, svc, f.store)
	media.RegisterMusic(mux, svc, pgmedia.Store{Core: f.store})
	server := httptest.NewServer(mux)
	defer server.Close()
	t.Logf("catalog loopback HTTP at %s", server.URL)
	base := server.URL
	owner, member := login(t, base, "r3p-owner"), login(t, base, "r3p-member")
	const photos = "/api/photos/resources"
	type photoWire struct {
		Items []struct {
			Resource struct {
				ID string
			}
			Kind string `json:"resource_type"`
			Date string `json:"sort_date"`
			GPS  bool   `json:"has_gps"`
		}
		Next string `json:"next_cursor"`
	}
	page := getJSON[photoWire](t, owner, base, photos+"?limit=1&kind=photo&drive_id="+f.drive, 200)
	if len(page.Items) != 1 || page.Items[0].Kind != "file" || page.Items[0].Date == "" || page.Items[0].GPS || page.Next == "" {
		t.Fatalf("unexpected photo envelope: %+v", page)
	}
	next := getJSON[photoWire](t, owner, base, photos+"?limit=1&kind=photo&drive_id="+f.drive+"&cursor="+page.Next, 200)
	if len(next.Items) != 1 || next.Items[0].Resource.ID == page.Items[0].Resource.ID || next.Next != "" {
		t.Fatalf("unexpected second page: %+v", next)
	}
	request(t, owner, base, "GET", photos+"?kind=video&drive_id="+f.drive+"&cursor="+page.Next, nil, 400)
	allowed := getJSON[photoWire](t, member, base, photos, 200)
	if len(allowed.Items) != 1 || allowed.Items[0].Resource.ID != picture {
		t.Fatalf("member listing leaked unrelated photos: %+v", allowed)
	}
	metadata := getJSON[struct{ Width, Height int }](t, member, base, "/api/files/"+picture+"/metadata", 200)
	if metadata.Width != 400 || metadata.Height != 200 {
		t.Fatalf("missing PNG dimensions: %+v", metadata)
	}
	request(t, member, base, "GET", "/api/files/"+picture2+"/metadata", nil, 404)
	audio := getJSON[struct {
		FileID   string  `json:"file_id"`
		Duration float64 `json:"duration_secs"`
		Rate     int     `json:"sample_rate"`
	}](t, member, base, "/api/playlists/audio-metadata/"+first, 200)
	if audio.FileID != first || audio.Duration != 3 || audio.Rate != 8000 {
		t.Fatalf("bad WAV metadata: %+v", audio)
	}
	request(t, member, base, "GET", "/api/playlists/audio-metadata/"+second, nil, 404)
	makePlaylist := func(name string) media.Playlist {
		return changeJSON[media.Playlist](t, owner, base, "POST", "/api/playlists", 201, map[string]any{"name": name, "description": nil})
	}
	playlist := makePlaylist("Fixture mix")
	makePlaylist("Another mix")
	body, h := request(t, owner, base, "GET", "/api/playlists?limit=1", nil, 200)
	var listed []media.Playlist
	must(t, json.Unmarshal(body, &listed))
	if len(listed) != 1 || h.Get("X-Next-Cursor") != listed[0].ID {
		t.Fatalf("playlist page lacks continuation: %s %v", body, h)
	}
	route := "/api/playlists/" + playlist.ID
	request(t, member, base, "GET", route, nil, 404)
	updated := changeJSON[media.Playlist](t, owner, base, "PUT", route, 200, map[string]any{"cover_file_id": picture, "description": "local"})
	if updated.CoverFileID == nil || *updated.CoverFileID != picture {
		t.Fatalf("authorized cover was not set: %+v", updated)
	}
	added := changeJSON[[]media.Track](t, owner, base, "POST", route+"/tracks", 201, map[string]any{"file_ids": []string{first, second}})
	if len(added) != 2 || added[0].FileID != first || added[1].FileID != second {
		t.Fatalf("tracks were not added in order: %+v", added)
	}
	changeJSON[any](t, owner, base, "PUT", route+"/reorder", 204, map[string]any{"item_ids": []string{added[1].ID, added[0].ID}})
	trackList := getJSON[[]media.Track](t, owner, base, route+"/tracks", 200)
	if len(trackList) != 2 || trackList[0].ID != added[1].ID {
		t.Fatalf("tracks were not reordered: %+v", trackList)
	}
	changeJSON[any](t, owner, base, "POST", route+"/share", 204, media.PlaylistShare{UserID: f.member})
	shares := getJSON[[]media.PlaylistShare](t, owner, base, route+"/shares", 200)
	if len(shares) != 1 || shares[0].UserID != f.member || shares[0].CanWrite {
		t.Fatalf("unexpected shares: %+v", shares)
	}
	asMember := getJSON[media.Playlist](t, member, base, route, 200)
	trackList = getJSON[[]media.Track](t, member, base, route+"/tracks", 200)
	if asMember.TrackCount != 1 || len(trackList) != 1 || trackList[0].FileID != first {
		t.Fatalf("playlist share widened file access: %+v %+v", asMember, trackList)
	}
	changeJSON[any](t, member, base, "PUT", route, 403, map[string]any{"name": "Forbidden rename"})
	request(t, member, base, "GET", "/api/web/files/"+second+"/preview", nil, 404)
	changeJSON[any](t, owner, base, "POST", route+"/share", 204, media.PlaylistShare{UserID: f.member, CanWrite: true})
	changeJSON[media.Playlist](t, member, base, "PUT", route, 200, map[string]any{"name": "Allowed rename"})
	changeJSON[any](t, member, base, "POST", route+"/tracks", 404, map[string]any{"file_ids": []string{second}})
	changeJSON[any](t, member, base, "POST", route+"/share", 403, media.PlaylistShare{UserID: f.owner})
	changeJSON[any](t, member, base, "PUT", route+"/reorder", 400, map[string]any{"item_ids": []string{added[1].ID, added[0].ID}})
	changeJSON[any](t, member, base, "PUT", route+"/reorder", 204, map[string]any{"item_ids": []string{added[0].ID}})
	trackList = getJSON[[]media.Track](t, owner, base, route+"/tracks", 200)
	if len(trackList) != 2 || trackList[0].ID != added[1].ID {
		t.Fatalf("member reorder moved a hidden track: %+v", trackList)
	}
	_, err = f.pool.Exec(t.Context(), "DELETE FROM oxi_go.grants WHERE user_id=$1", f.member)
	must(t, err)
	asMember = getJSON[media.Playlist](t, member, base, route, 200)
	trackList = getJSON[[]media.Track](t, member, base, route+"/tracks", 200)
	allowed = getJSON[photoWire](t, member, base, photos, 200)
	if asMember.CoverFileID != nil || asMember.TrackCount != 0 || len(trackList) != 0 || len(allowed.Items) != 0 {
		t.Fatalf("revoked files remained in media catalog: %+v %+v %+v", asMember, trackList, allowed)
	}
	changeJSON[any](t, owner, base, "DELETE", route+"/share/"+f.member, 204, nil)
	request(t, member, base, "GET", route, nil, 404)
	request(t, member, base, "GET", route+"/tracks", nil, 404)
	changeJSON[any](t, owner, base, "DELETE", route+"/tracks/"+first, 204, nil)
	changeJSON[any](t, owner, base, "DELETE", route, 204, nil)
}

func getJSON[T any](t *testing.T, c *http.Client, base, path string, status int) (value T) {
	t.Helper()
	body, _ := request(t, c, base, "GET", path, nil, status)
	must(t, json.Unmarshal(body, &value))
	return
}

func changeJSON[T any](t *testing.T, c *http.Client, base, method, path string, status int, value any) (result T) {
	t.Helper()
	raw, err := json.Marshal(value)
	must(t, err)
	body, _ := request(t, c, base, method, path, sessionHeaders(t, c, base, "application/json"), status, raw)
	if len(body) > 0 {
		must(t, json.Unmarshal(body, &result))
	}
	return
}
