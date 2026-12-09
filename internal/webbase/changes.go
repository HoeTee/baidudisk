package webbase

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/download"
	"github.com/AtalayaLabs/OxiCloud/internal/identity"
	"github.com/AtalayaLabs/OxiCloud/internal/operations"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/core"
	pgoperations "github.com/AtalayaLabs/OxiCloud/internal/postgres/operations"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
	"github.com/jackc/pgx/v5"
)

type changeFilter struct {
	Days    int
	Person  string
	Order   operations.ChangeOrder
	PerLane int
}

type changeCursor struct {
	User   contract.UserID
	Filter changeFilter
	Until  time.Time
	After  *operations.ChangePosition
}

type changeItem struct {
	Resource  core.ChangedFile `json:"resource"`
	Modifier  string           `json:"modifier_id"`
	Changed   time.Time        `json:"changed_at"`
	LaneTotal *int64           `json:"lane_total"`
}

func parseChangeQuery(raw string) (filter changeFilter, limit int, cursor string, err error) {
	filter = changeFilter{Days: 30, Order: operations.ChangedAt}
	limit = 50
	q, err := url.ParseQuery(raw)
	if err != nil {
		return filter, limit, "", upload.ErrInvalid
	}
	for k, values := range q {
		if len(values) != 1 || values[0] == "" {
			return filter, limit, "", upload.ErrInvalid
		}
		value := values[0]
		switch k {
		case "days":
			filter.Days, err = strconv.Atoi(value)
		case "per_lane":
			filter.PerLane, err = strconv.Atoi(value)
		case "limit":
			limit, err = strconv.Atoi(value)
		case "order_by":
			filter.Order = operations.ChangeOrder(value)
		case "person":
			filter.Person = value
		case "cursor":
			cursor = value
		default:
			return filter, limit, "", upload.ErrInvalid
		}
		if err != nil {
			return filter, limit, "", upload.ErrInvalid
		}
	}
	if filter.Days < 1 || filter.Days > 90 || limit < 0 || len(cursor) > 2048 {
		return filter, limit, "", upload.ErrInvalid
	}
	return filter, min(200, max(1, limit)), cursor, nil
}

func changeSignature(key [32]byte, body string) string {
	mac := hmac.New(sha256.New, key[:])
	mac.Write([]byte(body))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (a *API) RegisterChanges(mux *http.ServeMux, key [32]byte) {
	mux.HandleFunc("GET /api/files/recent-changes", a.endpoint(200, func(_ http.ResponseWriter, r *http.Request, p contract.Principal) (any, error) {
		filter, limit, cursor, err := parseChangeQuery(r.URL.RawQuery)
		if err != nil {
			return nil, err
		}
		now := time.Now().UTC()
		state := changeCursor{User: p.UserID, Filter: filter, Until: now}
		if cursor != "" {
			payload, signature, ok := strings.Cut(cursor, ".")
			if !ok || !hmac.Equal([]byte(changeSignature(key, payload)), []byte(signature)) {
				return nil, upload.ErrInvalid
			}
			raw, err := base64.RawURLEncoding.DecodeString(payload)
			if err != nil || json.Unmarshal(raw, &state) != nil || state.User != p.UserID ||
				state.Filter != filter || state.After == nil || state.Until.After(now) || now.Sub(state.Until) > 30*time.Minute {
				return nil, upload.ErrInvalid
			}
		}
		query := operations.ChangeQuery{
			From: state.Until.AddDate(0, 0, -filter.Days), Until: state.Until, PersonID: filter.Person,
			Order: filter.Order, After: state.After, Limit: limit, PerLane: filter.PerLane,
		}
		if query.Validate() != nil {
			return nil, upload.ErrInvalid
		}
		result := struct {
			Items []changeItem `json:"items"`
			Next  *string      `json:"next_cursor"`
		}{Items: []changeItem{}}
		err = pgx.BeginFunc(r.Context(), a.core.Pool, func(tx pgx.Tx) error {
			reader := pgoperations.ChangesReader{BeginRead: a.core.BeginRead}
			page, err := reader.Read(r.Context(), tx, p, query)
			if err != nil || len(page.Items) == 0 {
				return err
			}
			ids := make([]string, 0, len(page.Items))
			for _, touch := range page.Items {
				ids = append(ids, touch.FileID)
			}
			metadata, err := a.core.ChangesMetadata(r.Context(), tx, p, ids)
			if err != nil {
				return err
			}
			for _, touch := range page.Items {
				item, found := metadata[touch.FileID]
				if !found {
					return errors.New("Changes item disappeared during hydration")
				}
				result.Items = append(result.Items, changeItem{item, touch.ModifierID, touch.OccurredAt, touch.LaneTotal})
			}
			if page.Next != nil {
				state.After = page.Next
				raw, err := json.Marshal(state)
				if err != nil {
					return err
				}
				payload := base64.RawURLEncoding.EncodeToString(raw)
				next := payload + "." + changeSignature(key, payload)
				result.Next = &next
			}
			return nil
		})
		switch {
		case errors.Is(err, download.ErrUnauthenticated):
			err = core.ErrSession
		case errors.Is(err, download.ErrForbidden):
			err = core.ErrScope
		case errors.Is(err, download.ErrPasswordPending):
			err = identity.ErrPasswordPending
		}
		return result, err
	}))
}
