package core

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/library"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
	"github.com/jackc/pgx/v5"
)

type searchMeta struct {
	Score int    `json:"score"`
	Via   string `json:"via,omitempty"`
}

type searchItem struct {
	libraryResource
	Meta searchMeta `json:"meta"`
}

type searchPage struct {
	libraryPage[searchItem]
	Milliseconds int64 `json:"query_time_ms"`
}

type suggestion struct {
	Name  string `json:"name"`
	Kind  string `json:"item_type"`
	ID    string `json:"id"`
	Path  string `json:"path"`
	MIME  string `json:"mime_type"`
	Score int    `json:"relevance_score"`
}

type suggestionPage struct {
	Items        []suggestion `json:"suggestions"`
	Milliseconds int64        `json:"query_time_ms"`
}

var likePattern = strings.NewReplacer(`\`, `\\`, "%", "\\%", "_", "\\_")

const searchCategories = `CASE
 WHEN n.kind='folder' THEN 'folder'
 WHEN v.mime LIKE 'image/%' THEN 'image'
 WHEN v.mime LIKE 'video/%' THEN 'video'
 WHEN v.mime LIKE 'audio/%' THEN 'audio'
 WHEN v.mime LIKE 'font/%' OR v.mime IN ('application/font-woff','application/vnd.ms-fontobject') THEN 'font'
 WHEN v.mime IN ('application/zip','application/gzip','application/x-gzip','application/x-tar',
  'application/x-bzip2','application/x-xz','application/x-7z-compressed','application/vnd.rar','application/x-rar-compressed') THEN 'archive'
 WHEN v.mime IN ('application/json','application/javascript','application/typescript','application/xml',
  'text/html','text/css','text/javascript','text/xml','text/x-shellscript') OR v.mime LIKE 'text/x-%' THEN 'code'
 WHEN v.mime='application/pdf' OR v.mime IN ('application/msword','application/rtf','application/vnd.ms-excel','application/vnd.ms-powerpoint')
  OR v.mime LIKE 'application/vnd.openxmlformats-officedocument.%'
  OR v.mime LIKE 'application/vnd.oasis.opendocument.%' THEN 'document'
 WHEN v.mime IN ('text/plain','application/octet-stream') THEN CASE
   WHEN n.name ~* '\.(ttf|otf|woff2?|eot|ttc)$' THEN 'font'
   WHEN n.name ~* '\.(zip|rar|7z|tar|gz|bz2|xz)$' THEN 'archive'
   WHEN n.name ~* '\.(go|rs|js|ts|tsx|jsx|svelte|vue|py|c|h|cpp|java|rb|sh|sql|html|css|json|xml|yml|yaml|ps1|toml|lua|php|cs)$' THEN 'code'
   WHEN n.name ~* '\.(png|jpe?g|gif|svg|webp|avif|bmp|tiff?|heic|jfif)$' THEN 'image'
   WHEN n.name ~* '\.(mp4|webm|mov|avi|mkv|m4v)$' THEN 'video'
   WHEN n.name ~* '\.(mp3|m4[ab]|ogg|opus|wav|flac|aac)$' THEN 'audio'
   WHEN v.mime='text/plain' OR n.name ~* '\.(txt|log|md|markdown|rst|rtf|pdf|docx?|odt|xlsx?|ods|csv|pptx?|odp)$' THEN 'document'
   ELSE 'unknown' END
 WHEN v.mime LIKE 'text/%' THEN 'document'
 ELSE 'unknown' END`

const nameScore = `CASE WHEN ` + libraryName + `=lower($2 COLLATE "default") THEN 100
 WHEN ` + libraryName + ` LIKE lower($3 COLLATE "default") THEN 85 ELSE 65 END`

const contentHits = `
 UNION ALL
 SELECT c.node_id,40 AS score
 FROM oxi_go.library_content c JOIN oxi_go.nodes n ON n.id=c.node_id AND n.current_version=c.source_version
 WHERE NOT n.trashed AND c.words @@ plainto_tsquery('simple',$2)`

const descendantOf = `EXISTS(WITH RECURSIVE parents(id,parent_id) AS (
 SELECT parent.id,parent.parent_id FROM oxi_go.nodes parent WHERE parent.id=n.parent_id
 UNION ALL SELECT parent.id,parent.parent_id FROM parents
 JOIN oxi_go.nodes parent ON parent.id=parents.parent_id WHERE parents.id<>$%[1]d::uuid
 ) SELECT FROM parents WHERE id=$%[1]d::uuid)`

func librarySearchSQL(q library.SearchQuery, actor contract.UserID) (prefix, from, where string, args []any) {
	where = `NOT n.trashed AND n.parent_id IS NOT NULL AND ` + libraryPermission
	args = []any{actor}
	from = " CROSS JOIN (SELECT 100 AS score) h"
	if q.Text != "" {
		pattern := likePattern.Replace(q.Text)
		args = append(args, q.Text, pattern+"%")
		matchPattern := "$3"
		if !q.Suggest {
			args = append(args, "%"+pattern+"%")
			matchPattern = "$4"
		}
		prefix = `WITH hits AS MATERIALIZED (
		 SELECT n.id,` + nameScore + ` AS score FROM oxi_go.nodes n
		 WHERE NOT n.trashed AND n.parent_id IS NOT NULL AND ` + libraryName + ` LIKE lower(` + matchPattern + ` COLLATE "default")`
		from = " JOIN hits h ON h.id=n.id"
		if q.Content {
			prefix += contentHits + "), ranked AS (SELECT id,max(score) AS score FROM hits GROUP BY id"
			from = " JOIN ranked h ON h.id=n.id"
		}
		prefix += ")"
	}
	if q.Folder != "" {
		args = append(args, q.Folder)
		if q.Recursive {
			where += " AND " + fmt.Sprintf(descendantOf, len(args))
		} else {
			where += fmt.Sprintf(" AND n.parent_id=$%d::uuid", len(args))
		}
	}
	if q.Kinds != nil {
		args = append(args, q.Kinds)
		where += fmt.Sprintf(" AND n.kind=ANY($%d::text[])", len(args))
	}
	if q.Category != "" && q.Category != "all" {
		args = append(args, q.Category)
		where += fmt.Sprintf(" AND (%s)=$%d", searchCategories, len(args))
	}
	for _, bound := range []struct {
		value  *int64
		filter string
	}{
		{q.MinSize, "n.kind='file' AND o.size >= $%d"},
		{q.MaxSize, "n.kind='file' AND o.size <= $%d"},
		{q.CreatedAfter, "n.created_at >= to_timestamp($%d::bigint)"},
		{q.CreatedBefore, "n.created_at <= to_timestamp($%d::bigint)"},
		{q.ModifiedAfter, "(" + libraryModified + ") >= to_timestamp($%d::bigint)"},
		{q.ModifiedBefore, "(" + libraryModified + ") <= to_timestamp($%d::bigint)"},
	} {
		if bound.value != nil {
			args = append(args, *bound.value)
			where += " AND " + fmt.Sprintf(bound.filter, len(args))
		}
	}
	return
}

func (s Store) SearchLibrary(ctx context.Context, p contract.Principal, q library.SearchQuery) (any, error) {
	started := time.Now()
	switch q.Category {
	case "", "all", "folder", "image", "video", "audio", "document", "archive", "code", "font", "unknown":
	default:
		return nil, upload.ErrInvalid
	}
	order := libraryAxis(q.PageQuery, "")
	if q.Order == "relevance" {
		order.primary, order.descending = `lpad(h.score::text,3,'0')`, true
	}
	key := q
	key.Cursor = ""
	pos, err := librarySort(q.PageQuery, order, key, p.UserID)
	if err != nil || q.Suggest && q.Limit > 20 || !q.Suggest && q.Limit == 0 ||
		q.Folder != "" && !upload.IsUUID(q.Folder) {
		return nil, upload.ErrInvalid
	}
	page := searchPage{libraryPage: libraryPage[searchItem]{Items: []searchItem{}}}
	suggestions := suggestionPage{Items: []suggestion{}}
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := s.BeginRead(ctx, tx, p); err != nil {
			return err
		}
		if q.Folder != "" {
			if _, err := require(ctx, tx, p, q.Folder, "folder", readLevel, false); err != nil {
				return libraryTargetError(err)
			}
		}
		if q.Suggest && (q.Limit == 0 || q.Text == "") {
			return nil
		}
		prefix, from, where, args := librarySearchSQL(q, p.UserID)
		var scores []*int
		resources, next, err := s.libraryRows(ctx, tx, p, q.PageQuery, pos, order, prefix, ",h.score", from, where, args, func() []any {
			score := new(int)
			scores = append(scores, score)
			return []any{score}
		})
		if err != nil {
			return err
		}
		for i, resource := range resources {
			score := *scores[i]
			if q.Suggest {
				r := resource.Resource
				mime := r.MIME
				if resource.Kind == "folder" {
					mime = "directory"
				}
				suggestions.Items = append(suggestions.Items, suggestion{r.Name, resource.Kind, r.ID, r.Path, mime, score})
				continue
			}
			via := ""
			if q.Text != "" {
				via = "name"
				if score == 40 {
					via = "content"
				}
			}
			page.Items = append(page.Items, searchItem{resource, searchMeta{Score: score, Via: via}})
		}
		page.Next = next
		return nil
	})
	elapsed := time.Since(started).Milliseconds()
	if q.Suggest {
		suggestions.Milliseconds = elapsed
		return suggestions, err
	}
	page.Milliseconds = elapsed
	return page, err
}
