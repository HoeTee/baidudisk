package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"regexp"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/postgres/core"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
	"github.com/jackc/pgx/v5"
)

const peerEmail = "go-peer@example.test"
const peerPassword = "GoCompat-Peer-Only!"

var fixtureName = regexp.MustCompile(`^(compat-[a-z0-9_]+|[iv][1]_fixture_[a-z0-9_]+)$`)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	cfg, err := pgx.ParseConfig(os.Getenv("OXICLOUD_COMPAT_DB"))
	if err != nil {
		return errors.New("set OXICLOUD_COMPAT_DB to the disposable loopback fixture URL")
	}
	if !net.ParseIP(cfg.Host).IsLoopback() || cfg.TLSConfig != nil || len(cfg.Fallbacks) != 0 || !fixtureName.MatchString(cfg.Database) {
		return errors.New("fixture tool requires a numeric loopback host, sslmode=disable and a dedicated fixture database name")
	}
	args := os.Args[1:]
	if len(args) != 2 {
		return errors.New("usage: go-fixture seed OWNER-EMAIL | revoke GRANT | restore GRANT | expire-upload UPLOAD | expire-archive ARCHIVE | expire-access USER")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	if args[0] == "expire-access" {
		if !upload.IsUUID(args[1]) {
			return errors.New("expected a canonical user UUID")
		}
		result, err := conn.Exec(ctx, `UPDATE oxi_go.sessions SET access_expires_at=clock_timestamp()-interval '1 sec' WHERE user_id=$1 AND NOT revoked`, args[1])
		if err == nil && result.RowsAffected() == 0 {
			return errors.New("no active fixture session")
		}
		return err
	}
	return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		var fence bool
		if err := tx.QueryRow(ctx, `SELECT singleton FROM oxi_go.policy_fence FOR UPDATE`).Scan(&fence); err != nil {
			return err
		}
		if args[0] == "seed" {
			return seed(ctx, tx, args[1])
		}
		if !upload.IsUUID(args[1]) {
			return errors.New("expected a canonical UUID")
		}
		statements := map[string]string{
			"revoke":         `UPDATE oxi_go.grants SET expires_at=clock_timestamp()-interval '1 sec' WHERE id=$1`,
			"restore":        `UPDATE oxi_go.grants SET expires_at=NULL WHERE id=$1`,
			"expire-upload":  `UPDATE oxi_go.upload_sessions SET expires_at=clock_timestamp()-interval '1 sec' WHERE id=$1`,
			"expire-archive": `UPDATE oxi_go.archive_jobs SET expires_at=clock_timestamp()-interval '1 sec' WHERE id=$1`,
		}
		statement, ok := statements[args[0]]
		if !ok {
			return errors.New("unknown fixture operation")
		}
		result, err := tx.Exec(ctx, statement, args[1])
		if err != nil {
			return err
		}
		if result.RowsAffected() != 1 {
			return fmt.Errorf("expected one fixture row, affected %d", result.RowsAffected())
		}
		return nil
	})
}

func seed(ctx context.Context, tx pgx.Tx, ownerEmail string) error {
	var owner string
	if err := tx.QueryRow(ctx, `SELECT id FROM oxi_go.users WHERE email=$1 AND role='owner'`, ownerEmail).Scan(&owner); err != nil {
		return err
	}
	peer, personal, personalRoot := core.NewID(), core.NewID(), core.NewID()
	group, team, teamRoot, peerGrant := core.NewID(), core.NewID(), core.NewID(), core.NewID()
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO oxi_go.users(id,username,email,password,role) VALUES($1,'go-peer',$2,$3,'user')`, []any{peer, peerEmail, core.HashPassword(peerPassword, nil)}},
		{`INSERT INTO oxi_go.drives(id,root_id,kind,name,default_for) VALUES($1,$2,'personal','Peer personal',$3),($4,$5,'shared','Go fixture team',NULL)`, []any{personal, personalRoot, peer, team, teamRoot}},
		{`INSERT INTO oxi_go.nodes(id,drive_id,kind,name,owner_id) VALUES($1,$2,'folder','Peer personal',$3),($4,$5,'folder','Go fixture team',$6)`, []any{personalRoot, personal, peer, teamRoot, team, owner}},
		{`INSERT INTO oxi_go.drive_quota(id) VALUES($1),($2)`, []any{personal, team}},
		{`INSERT INTO oxi_go.user_quota(id) VALUES($1)`, []any{peer}},
		{`INSERT INTO oxi_go.groups(id) VALUES($1)`, []any{group}},
		{`INSERT INTO oxi_go.members(user_id,group_id) VALUES($1,$2)`, []any{peer, group}},
		{`INSERT INTO oxi_go.grants(id,node_id,user_id,level) VALUES($1,$2,$3,3),($4,$5,$6,3)`, []any{core.NewID(), personalRoot, peer, core.NewID(), teamRoot, owner}},
		{`INSERT INTO oxi_go.grants(id,node_id,group_id,level) VALUES($1,$2,$3,2)`, []any{peerGrant, teamRoot, group}},
	} {
		if _, err := tx.Exec(ctx, statement.sql, statement.args...); err != nil {
			return err
		}
	}
	return json.NewEncoder(os.Stdout).Encode(map[string]string{
		"owner_id": owner, "peer_id": peer, "peer_email": peerEmail, "team_drive": team, "team_root": teamRoot, "peer_grant": peerGrant,
	})
}
