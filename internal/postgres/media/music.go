package media

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/download"
	web "github.com/AtalayaLabs/OxiCloud/internal/media"
	"github.com/AtalayaLabs/OxiCloud/internal/objectstore"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/core"
	"github.com/jackc/pgx/v5"
)

type Store struct{ Core core.Store }

var audioMIMEs = []string{"audio/wav", "audio/wave", "audio/x-wav", "audio/mpeg"}

func (s Store) AudioDates(ctx context.Context, p contract.Principal, version contract.Version) (created, updated time.Time, err error) {
	err = s.Core.MediaTx(ctx, p, false, false, func(tx pgx.Tx) error {
		file, err := s.Core.MediaFile(ctx, tx, p, string(version.FileID))
		if err != nil {
			return err
		}
		if file.VersionID != string(version.ID) {
			return download.ErrNotFound
		}
		created, updated = file.Created.UTC(), file.Modified.UTC()
		return nil
	})
	return
}

func (s Store) Music(ctx context.Context, p contract.Principal, req web.MusicRequest) (result web.MusicResult, err error) {
	op := req.Operation
	err = s.Core.MediaTx(ctx, p, op.Write(), op.Sharing(), func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SET LOCAL statement_timeout='3s'"); err != nil {
			return err
		}
		switch op {
		case web.ListPlaylists:
			result, err = listPlaylists(ctx, tx, p, req)
			return err
		case web.CreatePlaylist:
			result.Body, err = s.savePlaylist(ctx, tx, p, req)
			return err
		}
		if err := requirePlaylist(ctx, tx, p, req); err != nil {
			return err
		}
		if op.Write() {
			result.Body, err = s.editPlaylist(ctx, tx, p, req)
			return err
		}
		switch op {
		case web.GetPlaylist:
			result.Body, err = onePlaylist(ctx, tx, p, req.Playlist)
		case web.ListTracks:
			result.Body, err = tracks(ctx, tx, p, req.Playlist, nil)
		case web.ListShares:
			result.Body, err = shares(ctx, tx, req.Playlist)
		default:
			err = download.ErrInvalid
		}
		return err
	})
	return result, err
}

func requirePlaylist(ctx context.Context, tx pgx.Tx, p contract.Principal, req web.MusicRequest) error {
	lock := " FOR SHARE"
	if req.Operation.Write() {
		lock = " FOR UPDATE"
	}
	var owner string
	query := `SELECT owner_id FROM oxi_go.media_playlists l WHERE id=$1
		AND (owner_id=$2 OR EXISTS(SELECT FROM oxi_go.media_playlist_shares s WHERE s.playlist_id=l.id AND s.user_id=$2))`
	if err := tx.QueryRow(ctx, query+lock, req.Playlist, p.UserID).Scan(&owner); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return download.ErrNotFound
		}
		return err
	}
	if owner == string(p.UserID) {
		return nil
	}
	var editor bool
	err := tx.QueryRow(ctx, "SELECT can_write FROM oxi_go.media_playlist_shares WHERE playlist_id=$1 AND user_id=$2",
		req.Playlist, p.UserID).Scan(&editor)
	if errors.Is(err, pgx.ErrNoRows) {
		return download.ErrNotFound
	}
	if err != nil {
		return err
	}
	if req.Operation.Sharing() || req.Operation == web.DeletePlaylist || req.Operation.Write() && !editor {
		return download.ErrForbidden
	}
	return nil
}

const trackSource = ` FROM oxi_go.media_playlist_tracks t
	JOIN oxi_go.nodes n ON n.id=t.file_id AND n.kind='file' AND NOT n.trashed
	JOIN oxi_go.versions v ON v.id=n.current_version
	JOIN oxi_go.objects o ON (o.backend,o.key)=(v.backend,v.object_key) AND NOT o.deleting
	WHERE v.backend=$3 AND v.mime=ANY($4::text[]) AND oxi_go.permission(n.id,$2,n.drive_id,false)>=1`

const playlistFields = `l.id,l.name,l.description,l.owner_id,
	(SELECT n.id FROM oxi_go.nodes n JOIN oxi_go.versions v ON v.id=n.current_version
	 JOIN oxi_go.objects o ON (o.backend,o.key)=(v.backend,v.object_key) AND NOT o.deleting
	 WHERE n.id=l.cover_file_id AND n.kind='file' AND NOT n.trashed AND v.mime='image/png'
	 AND v.backend=$3 AND oxi_go.permission(n.id,$2,n.drive_id,false)>=1),
	(SELECT count(*)` + trackSource + ` AND t.playlist_id=l.id),
	l.created_at,l.updated_at`

func scanPlaylist(row pgx.Row) (item web.Playlist, err error) {
	err = row.Scan(&item.ID, &item.Name, &item.Description, &item.OwnerID, &item.CoverFileID, &item.TrackCount, &item.CreatedAt, &item.UpdatedAt)
	return
}

func onePlaylist(ctx context.Context, tx pgx.Tx, p contract.Principal, id string) (web.Playlist, error) {
	return scanPlaylist(tx.QueryRow(ctx, "SELECT "+playlistFields+" FROM oxi_go.media_playlists l WHERE l.id=$1", id, p.UserID, objectstore.Backend, audioMIMEs))
}

func listPlaylists(ctx context.Context, tx pgx.Tx, p contract.Principal, req web.MusicRequest) (web.MusicResult, error) {
	if req.Limit < 1 || req.Limit > 100 {
		return web.MusicResult{}, download.ErrInvalid
	}
	rows, err := tx.Query(ctx, `WITH visible AS MATERIALIZED (
		SELECT id FROM (
			(SELECT id FROM oxi_go.media_playlists WHERE owner_id=$2 AND ($1='' OR id>nullif($1,'')::uuid) ORDER BY id LIMIT $5)
			UNION ALL
			(SELECT playlist_id FROM oxi_go.media_playlist_shares WHERE user_id=$2 AND ($1='' OR playlist_id>nullif($1,'')::uuid) ORDER BY playlist_id LIMIT $5)
		) ids ORDER BY id LIMIT $5
	) SELECT `+playlistFields+` FROM oxi_go.media_playlists l JOIN visible ON visible.id=l.id ORDER BY l.id`,
		req.Cursor, p.UserID, objectstore.Backend, audioMIMEs, req.Limit+1)
	if err != nil {
		return web.MusicResult{}, err
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (web.Playlist, error) { return scanPlaylist(row) })
	result := web.MusicResult{Body: items}
	if len(items) > req.Limit {
		result.Body, result.Next = items[:req.Limit], items[req.Limit-1].ID
	}
	return result, err
}

func tracks(ctx context.Context, tx pgx.Tx, p contract.Principal, playlist string, only []string) ([]web.Track, error) {
	rows, err := tx.Query(ctx, `SELECT t.id,t.playlist_id,t.file_id,t.position,
		t.added_at,n.name,o.size,v.mime`+trackSource+`
		AND t.playlist_id=$1 AND ($5::uuid[] IS NULL OR t.file_id=ANY($5::uuid[]))
		ORDER BY t.position LIMIT $6`, playlist, p.UserID, objectstore.Backend, audioMIMEs, only, web.MaxTracks)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (item web.Track, err error) {
		err = r.Scan(&item.ID, &item.PlaylistID, &item.FileID, &item.Position, &item.AddedAt, &item.Name, &item.Size, &item.MIME)
		return
	})
}

func shares(ctx context.Context, tx pgx.Tx, playlist string) ([]web.PlaylistShare, error) {
	rows, err := tx.Query(ctx, `SELECT s.user_id,s.can_write FROM oxi_go.media_playlist_shares s
		JOIN oxi_go.users u ON u.id=s.user_id AND u.active AND NOT u.external
		WHERE s.playlist_id=$1 ORDER BY s.user_id LIMIT $2`, playlist, web.MaxShares)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (share web.PlaylistShare, err error) {
		err = r.Scan(&share.UserID, &share.CanWrite)
		return
	})
}

func (s Store) savePlaylist(ctx context.Context, tx pgx.Tx, p contract.Principal, req web.MusicRequest) (web.Playlist, error) {
	var cover, description *string
	for _, item := range []struct {
		raw json.RawMessage
		out **string
	}{{req.Patch.Cover, &cover}, {req.Patch.Description, &description}} {
		if len(item.raw) > 0 && json.Unmarshal(item.raw, item.out) != nil {
			return web.Playlist{}, download.ErrInvalid
		}
	}
	if cover != nil {
		file, err := s.Core.MediaFile(ctx, tx, p, *cover)
		if err != nil {
			return web.Playlist{}, err
		}
		if file.MIME != "image/png" {
			return web.Playlist{}, download.ErrInvalid
		}
	}
	id := req.Playlist
	if req.Operation == web.CreatePlaylist {
		if req.Patch.Name == nil {
			return web.Playlist{}, download.ErrInvalid
		}
		id = core.NewID()
		if _, err := tx.Exec(ctx, `INSERT INTO oxi_go.media_playlists(id,owner_id,name,description,cover_file_id)
			VALUES($1,$2,$3,$4,$5)`, id, p.UserID, *req.Patch.Name, description, cover); err != nil {
			return web.Playlist{}, err
		}
	} else if _, err := tx.Exec(ctx, `UPDATE oxi_go.media_playlists SET name=coalesce($2,name),
		description=CASE WHEN $3 THEN $4 ELSE description END,
		cover_file_id=CASE WHEN $5 THEN $6 ELSE cover_file_id END,updated_at=clock_timestamp() WHERE id=$1`,
		id, req.Patch.Name, len(req.Patch.Description) > 0, description, len(req.Patch.Cover) > 0, cover); err != nil {
		return web.Playlist{}, err
	}
	return onePlaylist(ctx, tx, p, id)
}

func (s Store) editPlaylist(ctx context.Context, tx pgx.Tx, p contract.Principal, req web.MusicRequest) (any, error) {
	switch req.Operation {
	case web.UpdatePlaylist:
		return s.savePlaylist(ctx, tx, p, req)
	case web.DeletePlaylist:
		_, err := tx.Exec(ctx, "DELETE FROM oxi_go.media_playlists WHERE id=$1", req.Playlist)
		return nil, err
	case web.AddTracks:
		return addTracks(ctx, tx, p, req)
	case web.RemoveTrack:
		_, err := tx.Exec(ctx, "DELETE FROM oxi_go.media_playlist_tracks WHERE playlist_id=$1 AND file_id=$2", req.Playlist, req.Target)
		return nil, err
	case web.ReorderTracks:
		return nil, reorderTracks(ctx, tx, p, req)
	case web.SharePlaylist:
		if req.Share.UserID == string(p.UserID) {
			return nil, download.ErrInvalid
		}
		tag, err := tx.Exec(ctx, `INSERT INTO oxi_go.media_playlist_shares(playlist_id,user_id,can_write)
			SELECT $1,id,$3 FROM oxi_go.users WHERE id=$2 AND active AND NOT external
			AND (EXISTS(SELECT FROM oxi_go.media_playlist_shares WHERE playlist_id=$1 AND user_id=$2)
				OR (SELECT count(*) FROM oxi_go.media_playlist_shares WHERE playlist_id=$1)<$4)
			ON CONFLICT(playlist_id,user_id) DO UPDATE SET can_write=excluded.can_write`,
			req.Playlist, req.Share.UserID, req.Share.CanWrite, web.MaxShares)
		if err == nil && tag.RowsAffected() == 0 {
			err = download.ErrNotFound
		}
		return nil, err
	case web.RemoveShare:
		_, err := tx.Exec(ctx, "DELETE FROM oxi_go.media_playlist_shares WHERE playlist_id=$1 AND user_id=$2", req.Playlist, req.Target)
		return nil, err
	}
	return nil, download.ErrInvalid
}

func addTracks(ctx context.Context, tx pgx.Tx, p contract.Principal, req web.MusicRequest) ([]web.Track, error) {
	var accessible, existing, adding int
	err := tx.QueryRow(ctx, `WITH files AS (
		SELECT n.id FROM oxi_go.nodes n JOIN oxi_go.versions v ON v.id=n.current_version
		JOIN oxi_go.objects o ON (o.backend,o.key)=(v.backend,v.object_key) AND NOT o.deleting
		WHERE n.id=ANY($5::uuid[]) AND NOT n.trashed AND n.kind='file' AND v.backend=$3 AND v.mime=ANY($4::text[])
		AND oxi_go.permission(n.id,$2,n.drive_id,false)>=1
	) SELECT (SELECT count(*) FROM files),
		(SELECT count(*) FROM oxi_go.media_playlist_tracks WHERE playlist_id=$1),
		(SELECT count(*) FROM files f WHERE NOT EXISTS(SELECT FROM oxi_go.media_playlist_tracks t
		  WHERE t.playlist_id=$1 AND t.file_id=f.id))`, req.Playlist, p.UserID, objectstore.Backend, audioMIMEs, req.IDs).
		Scan(&accessible, &existing, &adding)
	if err != nil {
		return nil, err
	}
	if accessible != len(req.IDs) {
		return nil, download.ErrNotFound
	}
	if existing+adding > web.MaxTracks {
		return nil, download.ErrInvalid
	}
	ids := make([]string, len(req.IDs))
	for i := range ids {
		ids[i] = core.NewID()
	}
	_, err = tx.Exec(ctx, `INSERT INTO oxi_go.media_playlist_tracks(id,playlist_id,file_id,position)
		SELECT i.id,$1,i.file_id,i.position + coalesce((SELECT max(position) FROM oxi_go.media_playlist_tracks WHERE playlist_id=$1),-1)
		FROM unnest($2::uuid[],$3::uuid[]) WITH ORDINALITY AS i(id,file_id,position)
		ON CONFLICT(playlist_id,file_id) DO NOTHING`, req.Playlist, ids, req.IDs)
	if err != nil {
		return nil, err
	}
	return tracks(ctx, tx, p, req.Playlist, req.IDs)
}

func reorderTracks(ctx context.Context, tx pgx.Tx, p contract.Principal, req web.MusicRequest) error {
	visible, err := tracks(ctx, tx, p, req.Playlist, nil)
	if err != nil {
		return err
	}
	want := make([]string, 0, len(visible))
	positions := make([]int64, 0, len(visible))
	for _, track := range visible {
		want = append(want, track.ID)
		positions = append(positions, int64(track.Position))
	}
	proposed := slices.Clone(req.IDs)
	slices.Sort(want)
	slices.Sort(proposed)
	if !slices.Equal(want, proposed) {
		return download.ErrInvalid
	}
	// Reuse the visible slots. A playlist editor cannot move hidden tracks.
	_, err = tx.Exec(ctx, `UPDATE oxi_go.media_playlist_tracks t SET position=requested.position
		FROM unnest($2::uuid[],$3::bigint[]) AS requested(id,position)
		WHERE t.playlist_id=$1 AND t.id=requested.id`, req.Playlist, req.IDs, positions)
	return err
}
