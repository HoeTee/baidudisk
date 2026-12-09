package legacy

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/legacy"
)

// User is one auth.users row. Password keeps the PHC string; nothing here
// decides how it maps onto oxi_go.users.
type User struct {
	ID          string
	Username    *string
	Email       *string
	Password    *string
	Role        *string
	Active      bool
	External    bool
	Opaque      bool
	ForceChange bool
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

type Group struct {
	ID          string
	Name        *string
	Description *string
	Virtual     bool
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// GroupMember is one subject_group_members edge; exactly one of User or Group
// is set, as in the source table.
type GroupMember struct {
	Group       string
	User        *string
	MemberGroup *string
}

type Drive struct {
	ID         string
	Kind       string
	DefaultFor *string
	RootFolder string
	QuotaBytes *int64
	UsedBytes  *int64
	Policies   []byte
	CreatedAt  time.Time
}

type Folder struct {
	ID        string
	Drive     string
	Parent    *string
	Name      string
	Trashed   bool
	CreatedBy *string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// ExportFile is one storage.files row with its blob layout resolved.
type ExportFile struct {
	ID             string
	Drive          string
	Folder         *string
	OriginalFolder *string
	Name           string
	CreatedBy      *string
	MIME           string
	Trashed        bool
	CreatedAt      time.Time
	UpdatedAt      time.Time
	Layout         legacy.Layout
}

type Grant struct {
	ID          string
	SubjectType string
	SubjectID   string
	Resource    string
	ResourceID  string
	Role        string
	GrantedBy   *string
	GrantedAt   time.Time
	ExpiresAt   *time.Time
}

// Share is one public link. ExpiresAt comes from the token grant that
// authorises it; nil expires never. HasGrant is false when the token grant is
// gone, which the Rust API only produces by deleting the share.
type Share struct {
	ID            string
	ItemID        string
	ItemName      *string
	ItemType      string
	Token         string
	PasswordHash  *string
	CreatedBy     string
	CreatedAt     int64
	AccessCount   *int64
	MaxDownloads  *int64
	DownloadCount *int64
	ExpiresAt     *time.Time
	HasGrant      bool
}

// Export is the whole legacy catalog captured inside the pinned snapshot.
type Export struct {
	Proof        Proof
	Users        []User
	Groups       []Group
	GroupMembers []GroupMember
	Drives       []Drive
	Folders      []Folder
	Files        []ExportFile
	Grants       []Grant
	Shares       []Share
}

// ExportSnapshot reads every row the importer needs. It runs inside the
// repeatable-read transaction opened by Open, so every table reflects one
// catalog state.
func (s *Snapshot) ExportSnapshot(ctx context.Context) (*Export, error) {
	ex := &Export{Proof: s.Proof}
	var err error
	if ex.Users, err = s.users(ctx); err != nil {
		return nil, err
	}
	if ex.Groups, err = s.groups(ctx); err != nil {
		return nil, err
	}
	if ex.GroupMembers, err = s.groupMembers(ctx); err != nil {
		return nil, err
	}
	if ex.Drives, err = s.drives(ctx); err != nil {
		return nil, err
	}
	if ex.Folders, err = s.folders(ctx); err != nil {
		return nil, err
	}
	if ex.Files, err = s.files(ctx); err != nil {
		return nil, err
	}
	if ex.Grants, err = s.grants(ctx); err != nil {
		return nil, err
	}
	if ex.Shares, err = s.shares(ctx); err != nil {
		return nil, err
	}
	return ex, nil
}

func (s *Snapshot) users(ctx context.Context) ([]User, error) {
	rows, err := s.tx.Query(ctx, `
		SELECT id::text, username, email, password_hash, role::text, active, is_external,
		       opaque_envelope IS NOT NULL, force_password_change_at_next_login, created_at, updated_at
		FROM auth.users ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var users []User
	for rows.Next() {
		var u User
		if err := rows.Scan(&u.ID, &u.Username, &u.Email, &u.Password, &u.Role, &u.Active, &u.External,
			&u.Opaque, &u.ForceChange, &u.CreatedAt, &u.UpdatedAt); err != nil {
			return nil, err
		}
		users = append(users, u)
	}
	return users, rows.Err()
}

func (s *Snapshot) groups(ctx context.Context) ([]Group, error) {
	rows, err := s.tx.Query(ctx, `
		SELECT id::text, name, description, is_virtual, created_at, updated_at
		FROM auth.subject_groups ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var groups []Group
	for rows.Next() {
		var g Group
		if err := rows.Scan(&g.ID, &g.Name, &g.Description, &g.Virtual, &g.CreatedAt, &g.UpdatedAt); err != nil {
			return nil, err
		}
		groups = append(groups, g)
	}
	return groups, rows.Err()
}

func (s *Snapshot) groupMembers(ctx context.Context) ([]GroupMember, error) {
	rows, err := s.tx.Query(ctx, `
		SELECT group_id::text, member_user_id::text, member_group_id::text
		FROM auth.subject_group_members ORDER BY group_id, coalesce(member_user_id, member_group_id)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var members []GroupMember
	for rows.Next() {
		var m GroupMember
		if err := rows.Scan(&m.Group, &m.User, &m.MemberGroup); err != nil {
			return nil, err
		}
		if (m.User == nil) == (m.MemberGroup == nil) {
			return nil, fmt.Errorf("%w: group %s membership must name exactly one subject", legacy.ErrIntegrity, m.Group)
		}
		members = append(members, m)
	}
	return members, rows.Err()
}

func (s *Snapshot) drives(ctx context.Context) ([]Drive, error) {
	rows, err := s.tx.Query(ctx, `
		SELECT id::text, kind, default_for_user::text, root_folder_id::text, quota_bytes, used_bytes,
		       policies, created_at
		FROM storage.drives ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var drives []Drive
	for rows.Next() {
		var d Drive
		if err := rows.Scan(&d.ID, &d.Kind, &d.DefaultFor, &d.RootFolder, &d.QuotaBytes, &d.UsedBytes,
			&Policies{&d.Policies}, &d.CreatedAt); err != nil {
			return nil, err
		}
		drives = append(drives, d)
	}
	return drives, rows.Err()
}

// Policies scans a jsonb column so a NULL policy bag becomes an empty object
// instead of a scan error.
type Policies struct{ Raw *[]byte }

func (p Policies) Scan(value any) error {
	switch v := value.(type) {
	case nil:
		*p.Raw = []byte("{}")
	case []byte:
		*p.Raw = append([]byte(nil), v...)
	case string:
		*p.Raw = []byte(v)
	default:
		return errors.New("unsupported policy bag type")
	}
	return nil
}

func (s *Snapshot) folders(ctx context.Context) ([]Folder, error) {
	rows, err := s.tx.Query(ctx, `
		SELECT id::text, drive_id::text, parent_id::text, name, is_trashed, created_by::text, created_at, updated_at
		FROM storage.folders ORDER BY drive_id, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var folders []Folder
	for rows.Next() {
		var f Folder
		if err := rows.Scan(&f.ID, &f.Drive, &f.Parent, &f.Name, &f.Trashed, &f.CreatedBy, &f.CreatedAt, &f.UpdatedAt); err != nil {
			return nil, err
		}
		folders = append(folders, f)
	}
	return folders, rows.Err()
}

// manifestLayout applies the same catalog checks as Resolve to one row of the
// set-based file query: counts agree, pieces cover the file, and the whole
// blob row matches when there is no manifest.
func manifestLayout(file legacy.Layout, total *int64, count *int, hashes []string, sizes []int64,
	hashCount, sizeCount int, blobSize *int64) (legacy.Layout, error) {
	if count == nil {
		if blobSize == nil {
			return file, fmt.Errorf("%w: no whole blob row for %s", legacy.ErrMissing, file.Hash)
		}
		if *blobSize != file.Size {
			return file, fmt.Errorf("%w: whole blob row size differs from file", legacy.ErrIntegrity)
		}
		return file, nil
	}
	if hashes == nil || sizes == nil || *total != file.Size || *count != hashCount || *count != sizeCount ||
		*count != len(hashes) || *count != len(sizes) {
		return file, fmt.Errorf("%w: inconsistent chunk manifest row", legacy.ErrIntegrity)
	}
	file.Pieces = make([]legacy.Piece, *count)
	for i := range *count {
		file.Pieces[i] = legacy.Piece{Hash: hashes[i], Size: sizes[i]}
	}
	return file, nil
}

func (s *Snapshot) files(ctx context.Context) ([]ExportFile, error) {
	rows, err := s.tx.Query(ctx, `
		SELECT f.id::text, f.drive_id::text, f.folder_id::text, f.original_folder_id::text, f.name,
		       f.created_by::text, f.mime_type, f.is_trashed, f.created_at, f.updated_at,
		       f.blob_hash, f.size, m.total_size, m.chunk_count,
		       CASE WHEN cardinality(m.chunk_hashes) <= $1 AND coalesce(array_ndims(m.chunk_hashes), 1) = 1
		            THEN array_remove(m.chunk_hashes, NULL) END,
		       CASE WHEN cardinality(m.chunk_sizes) <= $1 AND coalesce(array_ndims(m.chunk_sizes), 1) = 1
		            THEN array_remove(m.chunk_sizes, NULL) END,
		       coalesce(cardinality(m.chunk_hashes), 0), coalesce(cardinality(m.chunk_sizes), 0), b.size
		FROM storage.files f
		LEFT JOIN storage.chunk_manifests m ON m.file_hash = f.blob_hash
		LEFT JOIN storage.blobs b ON b.hash = f.blob_hash
		ORDER BY f.id`, legacy.MaxPieces)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var files []ExportFile
	manifests := map[string]int{}
	for rows.Next() {
		var f ExportFile
		var total *int64
		var count *int
		var hashes []string
		var sizes []int64
		var hashCount, sizeCount int
		var blobSize *int64
		if err := rows.Scan(&f.ID, &f.Drive, &f.Folder, &f.OriginalFolder, &f.Name, &f.CreatedBy, &f.MIME,
			&f.Trashed, &f.CreatedAt, &f.UpdatedAt, &f.Layout.Hash, &f.Layout.Size, &total, &count,
			&hashes, &sizes, &hashCount, &sizeCount, &blobSize); err != nil {
			return nil, err
		}
		layout, err := manifestLayout(f.Layout, total, count, hashes, sizes, hashCount, sizeCount, blobSize)
		if err != nil {
			return nil, fmt.Errorf("file %s: %w", f.ID, err)
		}
		f.Layout = layout
		if count != nil {
			manifests[f.Layout.Hash] = *count
		}
		files = append(files, f)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := s.checkManifestPieces(ctx, manifests); err != nil {
		return nil, err
	}
	return files, nil
}

// checkManifestPieces proves every manifest piece has a catalog row with the
// declared size, the set-based form of the per-file check in Resolve.
func (s *Snapshot) checkManifestPieces(ctx context.Context, manifests map[string]int) error {
	if len(manifests) == 0 {
		return nil
	}
	rows, err := s.tx.Query(ctx, `
		SELECT m.file_hash, count(*)
		FROM storage.chunk_manifests m
		JOIN LATERAL unnest(m.chunk_hashes, m.chunk_sizes) AS piece(hash, size) ON true
		JOIN storage.blobs b ON b.hash = piece.hash AND b.size = piece.size
		WHERE cardinality(m.chunk_hashes) <= $1 AND cardinality(m.chunk_sizes) <= $1
		GROUP BY m.file_hash`, legacy.MaxPieces)
	if err != nil {
		return err
	}
	defer rows.Close()
	matched := map[string]int{}
	for rows.Next() {
		var hash string
		var n int
		if err := rows.Scan(&hash, &n); err != nil {
			return err
		}
		matched[hash] = n
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for hash, want := range manifests {
		if matched[hash] != want {
			return fmt.Errorf("%w: missing or mismatched chunk catalog row for %s", legacy.ErrIntegrity, hash)
		}
	}
	return nil
}

func (s *Snapshot) grants(ctx context.Context) ([]Grant, error) {
	rows, err := s.tx.Query(ctx, `
		SELECT id::text, subject_type::text, subject_id::text, resource_type::text, resource_id::text,
		       role::text, granted_by::text, granted_at, expires_at
		FROM storage.role_grants ORDER BY granted_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var grants []Grant
	for rows.Next() {
		var g Grant
		if err := rows.Scan(&g.ID, &g.SubjectType, &g.SubjectID, &g.Resource, &g.ResourceID, &g.Role,
			&g.GrantedBy, &g.GrantedAt, &g.ExpiresAt); err != nil {
			return nil, err
		}
		grants = append(grants, g)
	}
	return grants, rows.Err()
}

func (s *Snapshot) shares(ctx context.Context) ([]Share, error) {
	rows, err := s.tx.Query(ctx, `
		SELECT s.id::text, s.item_id::text, s.item_name, s.item_type::text, s.token, s.password_hash,
		       s.created_by::text, s.created_at, s.access_count, s.max_downloads, s.download_count,
		       (SELECT g.expires_at FROM storage.role_grants g
		        WHERE g.subject_type = 'token' AND g.subject_id = s.id
		        ORDER BY g.expires_at DESC NULLS FIRST, g.id LIMIT 1),
		       EXISTS (SELECT 1 FROM storage.role_grants g
		               WHERE g.subject_type = 'token' AND g.subject_id = s.id)
		FROM storage.shares s ORDER BY s.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var shares []Share
	for rows.Next() {
		var sh Share
		if err := rows.Scan(&sh.ID, &sh.ItemID, &sh.ItemName, &sh.ItemType, &sh.Token, &sh.PasswordHash,
			&sh.CreatedBy, &sh.CreatedAt, &sh.AccessCount, &sh.MaxDownloads, &sh.DownloadCount,
			&sh.ExpiresAt, &sh.HasGrant); err != nil {
			return nil, err
		}
		shares = append(shares, sh)
	}
	return shares, rows.Err()
}

// Counts is the row census the importer records and the verifier re-checks.
type Counts struct {
	Users       int   `json:"users"`
	Groups      int   `json:"groups"`
	Members     int   `json:"members"`
	Drives      int   `json:"drives"`
	Folders     int   `json:"folders"`
	Files       int   `json:"files"`
	Versions    int   `json:"versions"`
	Objects     int   `json:"objects"`
	Grants      int   `json:"grants"`
	PublicLinks int   `json:"public_links"`
	Bytes       int64 `json:"bytes"`
}
