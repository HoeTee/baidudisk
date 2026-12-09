package legacy

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/legacy"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
)

// ErrPlan means the snapshot holds a shape the Go catalog cannot represent.
// The importer stops rather than guess.
var ErrPlan = errors.New("legacy snapshot cannot be represented in the Go catalog")

const (
	// DefaultQuota replaces a missing or non-positive legacy drive quota.
	DefaultQuota int64 = 1099511627776
	// InternalGroup is the Rust virtual group of every active internal user.
	InternalGroup = "00000000-0000-0000-0000-000000000001"
)

type PlannedUser struct {
	ID               string
	Username         *string
	Email            string
	Password         []byte
	Role             string
	Active           bool
	External         bool
	ForceChange      bool
	CredentialStatus string
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

type PlannedGroup struct {
	ID          string
	Name        *string
	Description *string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// PlannedNode is one folders-or-files row. File-only fields are zero for a
// folder.
type PlannedNode struct {
	ID        string
	DriveID   string
	ParentID  *string
	Kind      string
	Name      string
	OwnerID   string
	Trashed   bool
	TrashedAt *time.Time
	CreatedAt time.Time
	UpdatedAt time.Time

	VersionID string
	ObjectKey string
	MIME      string
	Size      int64
	Layout    legacy.Layout
}

type PlannedGrant struct {
	ID        string
	NodeID    string
	UserID    *string
	GroupID   *string
	Level     int
	GrantedAt time.Time
	GrantedBy *string
	ExpiresAt *time.Time
}

// PlannedLink is one public link. Revoked is set when the link must not be
// exposed: its token grant is gone, or its password could not be carried over.
type PlannedLink struct {
	ID            string
	Token         string
	ItemID        string
	ItemType      string
	Label         *string
	DriveID       string
	CreatorID     string
	PasswordHash  []byte
	CreatedAt     time.Time
	ExpiresAt     *time.Time
	Revoked       bool
	AccessCount   int64
	MaxDownloads  *int64
	DownloadCount int64
}

type PlannedQuota struct {
	ID         string
	Used       int64
	Quota      int64
	LegacyUsed *int64
}

type Plan struct {
	Users         []PlannedUser
	Groups        []PlannedGroup
	DirectMembers [][2]string
	GroupEdges    [][2]string
	Members       [][2]string
	Drives        []PlannedDrive
	Nodes         []PlannedNode
	Grants        []PlannedGrant
	Links         []PlannedLink
	UserQuota     []PlannedQuota
	DriveQuota    []PlannedQuota
	// ServerOwner is the single oxi_go role=owner account.
	ServerOwner string
	Warnings    []string
	Files       int
	Folders     int
	// Bytes is the decoded size of every imported file.
	Bytes int64
}

type PlannedDrive struct {
	ID           string
	RootID       string
	Name         string
	Kind         string
	DefaultFor   *string
	Overrides    []byte
	CreatedAt    time.Time
	Quota        int64
	Used         int64
	LegacyUsed   *int64
	OwnerID      string
	OwnerGranted bool
}

type planner struct {
	ex       *Export
	plan     *Plan
	users    map[string]PlannedUser
	groups   map[string]*PlannedGroup
	drives   map[string]*PlannedDrive
	roots    map[string]string
	nodes    map[string]*PlannedNode
	children map[string][]*PlannedNode
	rootOwn  map[string]string
}

// BuildPlan converts the export into target rows without touching a
// database. Every later write and verification reads this structure.
func BuildPlan(ex *Export) (*Plan, error) {
	p := &planner{ex: ex, plan: &Plan{}, users: map[string]PlannedUser{}, groups: map[string]*PlannedGroup{},
		drives: map[string]*PlannedDrive{}, roots: map[string]string{}, nodes: map[string]*PlannedNode{},
		children: map[string][]*PlannedNode{}, rootOwn: map[string]string{}}
	steps := []func() error{p.planUsers, p.planGroups, p.planDrives, p.collectRootOwners, p.planFolders,
		p.planFiles, p.checkSlots, p.planGrants, p.planLinks, p.planQuotas}
	for _, step := range steps {
		if err := step(); err != nil {
			return nil, err
		}
	}
	return p.plan, nil
}

func uuidID(kind, id string) error {
	if !upload.IsUUID(id) {
		return fmt.Errorf("%w: %s id %q is not a UUID", ErrPlan, kind, id)
	}
	return nil
}

// derivedUUID names an object or version from legacy identity so a repeated
// import addresses the same row. It is an RFC 9562 version-8 UUID.
func derivedUUID(domain string, parts ...string) string {
	sum := sha256.New()
	sum.Write([]byte(domain))
	for _, part := range parts {
		sum.Write([]byte(part))
		sum.Write([]byte{0})
	}
	var b [16]byte
	copy(b[:], sum.Sum(nil))
	b[6] = b[6]&0x0f | 0x80
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func (p *planner) warn(format string, args ...any) {
	p.plan.Warnings = append(p.plan.Warnings, fmt.Sprintf(format, args...))
}

func (p *planner) planUsers() error {
	type candidate struct {
		id   string
		role string
	}
	var owner *candidate
	for _, u := range p.ex.Users {
		if err := uuidID("user", u.ID); err != nil {
			return err
		}
		if u.Email == nil || strings.TrimSpace(*u.Email) == "" {
			return fmt.Errorf("%w: user %s has no email address", ErrPlan, u.ID)
		}
		role := "user"
		if u.Role != nil {
			switch *u.Role {
			case "owner", "admin", "user":
				role = *u.Role
			default:
				return fmt.Errorf("%w: user %s has unknown role %q", ErrPlan, u.ID, *u.Role)
			}
		}
		credential := legacy.ImportCredential(u.Password, u.External, u.ID)
		pu := PlannedUser{ID: u.ID, Username: u.Username, Email: *u.Email, Password: credential.Password,
			Role: role, Active: u.Active, External: u.External, ForceChange: u.ForceChange || credential.ForceChange,
			CredentialStatus: credential.Status, CreatedAt: u.CreatedAt, UpdatedAt: u.UpdatedAt}
		p.users[u.ID] = pu
		eligible := !u.External && u.Active && u.Username != nil && strings.TrimSpace(*u.Username) != ""
		if eligible && (role == "owner" || role == "admin") {
			// Rows arrive ordered by created_at, id, so the first match is the
			// deterministic pick; owners outrank admins.
			if owner == nil || role == "owner" && owner.role != "owner" {
				owner = &candidate{id: u.ID, role: role}
			}
		}
	}
	if owner == nil {
		return fmt.Errorf("%w: no active internal account can be the server owner", ErrPlan)
	}
	p.plan.ServerOwner = owner.id
	ids := make([]string, 0, len(p.users))
	for id := range p.users {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	seenUser, seenMail := map[string]string{}, map[string]string{}
	for _, id := range ids {
		u := p.users[id]
		switch {
		case id == owner.id:
			u.Role = "owner"
		case u.Role == "owner" || u.Role == "admin":
			u.Role = "admin"
			if u.External {
				u.Role = "user"
			}
		}
		if u.Role == "owner" && (!u.Active || u.External) {
			return fmt.Errorf("%w: owner %s is inactive or external", ErrPlan, id)
		}
		if u.Username != nil {
			key := strings.ToLower(*u.Username)
			if other, ok := seenUser[key]; ok {
				return fmt.Errorf("%w: users %s and %s share the username", ErrPlan, other, id)
			}
			seenUser[key] = id
		}
		key := strings.ToLower(u.Email)
		if other, ok := seenMail[key]; ok {
			return fmt.Errorf("%w: users %s and %s share the email address", ErrPlan, other, id)
		}
		seenMail[key] = id
		p.plan.Users = append(p.plan.Users, u)
	}
	return nil
}

func (p *planner) planGroups() error {
	legacyGroups := map[string]Group{}
	for _, g := range p.ex.Groups {
		if err := uuidID("group", g.ID); err != nil {
			return err
		}
		legacyGroups[g.ID] = g
	}
	referenced := map[string]bool{}
	for _, g := range p.ex.Grants {
		if g.SubjectType == "group" {
			referenced[g.SubjectID] = true
		}
	}
	var edges, direct [][2]string
	for _, m := range p.ex.GroupMembers {
		switch {
		case m.User != nil:
			direct = append(direct, [2]string{m.Group, *m.User})
		case m.MemberGroup != nil:
			edges = append(edges, [2]string{m.Group, *m.MemberGroup})
			referenced[m.Group] = true
			referenced[*m.MemberGroup] = true
		}
	}
	// A virtual group has no editable row of its own; it exists only when a
	// grant or an edge reaches it.
	for _, g := range p.ex.Groups {
		if g.Virtual && !referenced[g.ID] {
			continue
		}
		pg := PlannedGroup{ID: g.ID, Name: g.Name, Description: g.Description, CreatedAt: g.CreatedAt, UpdatedAt: g.UpdatedAt}
		p.groups[g.ID] = &pg
	}
	for id := range referenced {
		if !upload.IsUUID(id) {
			return fmt.Errorf("%w: grant subject %q is not a UUID", ErrPlan, id)
		}
		if _, ok := p.groups[id]; !ok {
			if g, ok := legacyGroups[id]; ok {
				pg := PlannedGroup{ID: g.ID, Name: g.Name, Description: g.Description, CreatedAt: g.CreatedAt, UpdatedAt: g.UpdatedAt}
				p.groups[id] = &pg
			} else if id == InternalGroup {
				p.groups[id] = &PlannedGroup{ID: id, CreatedAt: p.plan.Users[0].CreatedAt, UpdatedAt: p.plan.Users[0].UpdatedAt}
			} else {
				return fmt.Errorf("%w: referenced group %s has no subject_groups row", ErrPlan, id)
			}
		}
	}
	// Names collide on lower(name), as the target index does.
	names := map[string]string{}
	ids := make([]string, 0, len(p.groups))
	for id := range p.groups {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		g := p.groups[id]
		if g.Name == nil {
			continue
		}
		key := strings.ToLower(*g.Name)
		if other, ok := names[key]; ok {
			return fmt.Errorf("%w: groups %s and %s share the name %q", ErrPlan, other, id, *g.Name)
		}
		names[key] = id
	}
	parents := map[string][]string{}
	for _, e := range edges {
		if _, ok := p.groups[e[0]]; !ok {
			return fmt.Errorf("%w: group %s has no subject_groups row", ErrPlan, e[0])
		}
		if _, ok := p.groups[e[1]]; !ok {
			return fmt.Errorf("%w: group %s has no subject_groups row", ErrPlan, e[1])
		}
		if e[0] == e[1] {
			return fmt.Errorf("%w: group %s contains itself", ErrPlan, e[0])
		}
		parents[e[1]] = append(parents[e[1]], e[0])
	}
	if err := acyclic(parents); err != nil {
		return err
	}
	for _, d := range direct {
		if _, ok := p.groups[d[0]]; !ok {
			return fmt.Errorf("%w: group %s has no subject_groups row", ErrPlan, d[0])
		}
		if _, ok := p.users[d[1]]; !ok {
			p.warn("skipped membership of missing user %s in group %s", d[1], d[0])
			continue
		}
		p.plan.DirectMembers = append(p.plan.DirectMembers, d)
	}
	members := map[[2]string]bool{}
	var project func(group, user string)
	project = func(group, user string) {
		if members[[2]string{group, user}] {
			return
		}
		members[[2]string{group, user}] = true
		for _, parent := range parents[group] {
			project(parent, user)
		}
	}
	for _, d := range p.plan.DirectMembers {
		project(d[0], d[1])
	}
	if _, ok := p.groups[InternalGroup]; ok {
		for _, u := range p.plan.Users {
			if u.Active && !u.External {
				project(InternalGroup, u.ID)
				p.plan.DirectMembers = append(p.plan.DirectMembers, [2]string{InternalGroup, u.ID})
			}
		}
	}
	for m := range members {
		p.plan.Members = append(p.plan.Members, [2]string{m[0], m[1]})
	}
	slices.SortFunc(p.plan.Members, func(a, b [2]string) int { return strings.Compare(a[0]+a[1], b[0]+b[1]) })
	slices.SortFunc(p.plan.DirectMembers, func(a, b [2]string) int { return strings.Compare(a[0]+a[1], b[0]+b[1]) })
	p.plan.GroupEdges = edges
	slices.SortFunc(p.plan.GroupEdges, func(a, b [2]string) int { return strings.Compare(a[0]+a[1], b[0]+b[1]) })
	for _, g := range p.groups {
		p.plan.Groups = append(p.plan.Groups, *g)
	}
	slices.SortFunc(p.plan.Groups, func(a, b PlannedGroup) int { return strings.Compare(a.ID, b.ID) })
	return nil
}

func acyclic(parents map[string][]string) error {
	state := map[string]int{}
	var visit func(string) error
	visit = func(node string) error {
		if state[node] == 1 {
			return fmt.Errorf("%w: group %s sits in a membership cycle", ErrPlan, node)
		}
		if state[node] == 2 {
			return nil
		}
		state[node] = 1
		for _, parent := range parents[node] {
			if err := visit(parent); err != nil {
				return err
			}
		}
		state[node] = 2
		return nil
	}
	for node := range parents {
		if err := visit(node); err != nil {
			return err
		}
	}
	return nil
}

func (p *planner) planDrives() error {
	folders := map[string]Folder{}
	for _, f := range p.ex.Folders {
		if err := uuidID("folder", f.ID); err != nil {
			return err
		}
		folders[f.ID] = f
	}
	for _, d := range p.ex.Drives {
		if err := uuidID("drive", d.ID); err != nil {
			return err
		}
		if d.Kind != "personal" && d.Kind != "shared" {
			return fmt.Errorf("%w: drive %s has kind %q", ErrPlan, d.ID, d.Kind)
		}
		root, ok := folders[d.RootFolder]
		if !ok {
			return fmt.Errorf("%w: drive %s root folder %s is missing", ErrPlan, d.ID, d.RootFolder)
		}
		if root.Drive != d.ID {
			return fmt.Errorf("%w: drive %s root folder belongs to drive %s", ErrPlan, d.ID, root.Drive)
		}
		var quota int64 = DefaultQuota
		if d.QuotaBytes != nil && *d.QuotaBytes > 0 {
			quota = *d.QuotaBytes
		}
		overrides, err := policyOverrides(d.Policies)
		if err != nil {
			return fmt.Errorf("drive %s: %w", d.ID, err)
		}
		if d.DefaultFor != nil {
			if d.Kind != "personal" {
				p.warn("shared drive %s names default user %s", d.ID, *d.DefaultFor)
			}
			if _, ok := p.users[*d.DefaultFor]; !ok {
				return fmt.Errorf("%w: drive %s defaults to missing user %s", ErrPlan, d.ID, *d.DefaultFor)
			}
		} else if d.Kind == "personal" {
			return fmt.Errorf("%w: personal drive %s has no default user", ErrPlan, d.ID)
		}
		pd := PlannedDrive{ID: d.ID, RootID: d.RootFolder, Name: root.Name, Kind: d.Kind, DefaultFor: d.DefaultFor,
			Overrides: overrides, CreatedAt: d.CreatedAt, Quota: quota, LegacyUsed: d.UsedBytes}
		p.drives[d.ID] = &pd
		p.roots[d.ID] = d.RootFolder
	}
	defaults := map[string]bool{}
	ids := make([]string, 0, len(p.drives))
	for id := range p.drives {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		d := p.drives[id]
		if d.DefaultFor != nil {
			if defaults[*d.DefaultFor] {
				return fmt.Errorf("%w: user %s is the default of several drives", ErrPlan, *d.DefaultFor)
			}
			defaults[*d.DefaultFor] = true
		}
		p.plan.Drives = append(p.plan.Drives, *d)
	}
	return nil
}

// policyOverrides renames writable to the read_only key the target trigger
// reads and validates the four knobs it casts. Unknown keys pass through so
// no legacy decision is dropped silently.
func policyOverrides(raw []byte) ([]byte, error) {
	var bag map[string]json.RawMessage
	if err := json.Unmarshal(raw, &bag); err != nil {
		return nil, fmt.Errorf("%w: policies is not a JSON object", ErrPlan)
	}
	out := map[string]json.RawMessage{}
	for key, value := range bag {
		out[key] = value
	}
	if writable, ok := bag["writable"]; ok && !isNull(writable) {
		if _, exists := out["read_only"]; !exists {
			var b bool
			if err := json.Unmarshal(writable, &b); err == nil {
				out["read_only"] = []byte(fmt.Sprintf("%t", !b))
			}
		}
	}
	for _, key := range []string{"forbid_public_links", "require_public_link_password", "read_only"} {
		value, ok := out[key]
		if !ok || isNull(value) {
			continue
		}
		var b bool
		if err := json.Unmarshal(value, &b); err != nil {
			return nil, fmt.Errorf("%w: policy %s is not a boolean", ErrPlan, key)
		}
		out[key] = []byte(fmt.Sprintf("%t", b))
	}
	if value, ok := out["max_public_link_days"]; ok && !isNull(value) {
		var days int64
		if err := json.Unmarshal(value, &days); err != nil || days <= 0 || days > 2147483647 {
			return nil, fmt.Errorf("%w: policy max_public_link_days must be a positive integer", ErrPlan)
		}
	}
	return json.Marshal(out)
}

func isNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

// collectRootOwners resolves the user holding the top grant on each drive
// root, which is the node-owner fallback when no creator is known.
func (p *planner) collectRootOwners() error {
	for _, g := range p.ex.Grants {
		if g.SubjectType != "user" || g.Role != "owner" {
			continue
		}
		root := g.ResourceID
		if g.Resource == "drive" {
			root = p.roots[g.ResourceID]
		}
		if p.roots[root] != root {
			continue
		}
		if _, ok := p.users[g.SubjectID]; !ok {
			continue
		}
		if current, ok := p.rootOwn[root]; !ok || g.ID < current {
			p.rootOwn[root] = g.SubjectID
		}
	}
	return nil
}

func (p *planner) planFolders() error {
	byID := map[string]Folder{}
	for _, f := range p.ex.Folders {
		byID[f.ID] = f
	}
	var order func(id string, seen map[string]bool) error
	order = func(id string, seen map[string]bool) error {
		if p.nodes[id] != nil {
			return nil
		}
		if seen[id] {
			return fmt.Errorf("%w: folder %s sits in a parent cycle", ErrPlan, id)
		}
		seen[id] = true
		f := byID[id]
		var parent *string
		if f.Parent != nil {
			if err := order(*f.Parent, seen); err != nil {
				return err
			}
			if byID[*f.Parent].Drive != f.Drive {
				return fmt.Errorf("%w: folder %s has a parent in another drive", ErrPlan, id)
			}
			parent = f.Parent
		}
		drive, ok := p.drives[f.Drive]
		if !ok {
			return fmt.Errorf("%w: folder %s belongs to missing drive %s", ErrPlan, id, f.Drive)
		}
		if parent == nil && id != drive.RootID {
			return fmt.Errorf("%w: drive %s has a second root folder %s", ErrPlan, f.Drive, id)
		}
		node := &PlannedNode{ID: id, DriveID: f.Drive, ParentID: parent, Kind: "folder", Name: f.Name,
			OwnerID: p.nodeOwner(f.CreatedBy, drive), Trashed: f.Trashed, CreatedAt: f.CreatedAt, UpdatedAt: f.UpdatedAt}
		if f.Trashed {
			at := f.UpdatedAt
			node.TrashedAt = &at
		}
		p.nodes[id] = node
		return nil
	}
	seen := map[string]bool{}
	for _, f := range p.ex.Folders {
		if err := order(f.ID, seen); err != nil {
			return err
		}
	}
	for driveID, root := range p.roots {
		if p.nodes[root] == nil {
			return fmt.Errorf("%w: drive %s root folder %s is missing", ErrPlan, driveID, root)
		}
	}
	// Emit parents before children: nodes(parent_id,drive_id) is an immediate
	// foreign key, so a child cannot precede its parent in one statement
	// stream.
	roots := make([]string, 0, len(p.roots))
	for _, root := range p.roots {
		roots = append(roots, root)
	}
	slices.Sort(roots)
	emitted := map[string]bool{}
	var emit func(id string)
	emit = func(id string) {
		if emitted[id] {
			return
		}
		emitted[id] = true
		p.plan.Nodes = append(p.plan.Nodes, *p.nodes[id])
		var children []string
		for _, f := range p.ex.Folders {
			if f.Parent != nil && *f.Parent == id {
				children = append(children, f.ID)
			}
		}
		slices.Sort(children)
		for _, child := range children {
			emit(child)
		}
	}
	for _, root := range roots {
		emit(root)
	}
	if len(emitted) != len(p.ex.Folders) {
		return fmt.Errorf("%w: %d folders are not reachable from a drive root", ErrPlan, len(p.ex.Folders)-len(emitted))
	}
	p.plan.Folders = len(p.ex.Folders)
	return nil
}

// checkSlots mirrors oxi_live_slot: two live children cannot share a parent
// and name. Roots have a NULL parent, which the index treats as distinct, and
// oxi_drive_root already allows one root per drive. Legacy kept folders and
// files apart, so a collision there must stop the import rather than rename
// user data.
func (p *planner) checkSlots() error {
	slots := map[[2]string]string{}
	for _, n := range p.plan.Nodes {
		if n.Trashed || n.ParentID == nil {
			continue
		}
		parent := ""
		if n.ParentID != nil {
			parent = *n.ParentID
		}
		if other, ok := slots[[2]string{parent, n.Name}]; ok {
			return fmt.Errorf("%w: nodes %s and %s share the live name %q", ErrPlan, other, n.ID, n.Name)
		}
		slots[[2]string{parent, n.Name}] = n.ID
	}
	return nil
}

func (p *planner) nodeOwner(createdBy *string, drive *PlannedDrive) string {
	if createdBy != nil {
		if _, ok := p.users[*createdBy]; ok {
			return *createdBy
		}
		p.warn("creator %s of a node in drive %s is not a user; owner falls back", *createdBy, drive.ID)
	}
	if drive.DefaultFor != nil {
		return *drive.DefaultFor
	}
	if owner, ok := p.rootOwn[drive.RootID]; ok {
		return owner
	}
	return p.plan.ServerOwner
}

func (p *planner) planFiles() error {
	folderIDs := map[string]bool{}
	for _, f := range p.ex.Folders {
		folderIDs[f.ID] = true
	}
	var nodes []PlannedNode
	for _, f := range p.ex.Files {
		if err := uuidID("file", f.ID); err != nil {
			return err
		}
		if !validLayout(f.Layout) {
			return fmt.Errorf("%w: file %s has an invalid blob layout", ErrPlan, f.ID)
		}
		drive, ok := p.drives[f.Drive]
		if !ok {
			return fmt.Errorf("%w: file %s belongs to missing drive %s", ErrPlan, f.ID, f.Drive)
		}
		parent := f.Folder
		if parent == nil || !folderIDs[*parent] {
			parent = f.OriginalFolder
		}
		if parent == nil || !folderIDs[*parent] {
			parent = &drive.RootID
		}
		if p.nodes[*parent] == nil || p.nodes[*parent].Kind != "folder" {
			return fmt.Errorf("%w: file %s has no parent folder", ErrPlan, f.ID)
		}
		if p.nodes[*parent].DriveID != f.Drive {
			return fmt.Errorf("%w: file %s has a parent in another drive", ErrPlan, f.ID)
		}
		mime := f.MIME
		if mime == "" {
			mime = "application/octet-stream"
		}
		node := PlannedNode{ID: f.ID, DriveID: f.Drive, ParentID: parent, Kind: "file", Name: f.Name,
			OwnerID: p.nodeOwner(f.CreatedBy, drive), Trashed: f.Trashed, CreatedAt: f.CreatedAt, UpdatedAt: f.UpdatedAt,
			VersionID: derivedUUID("oxicloud-legacy-import/version/v1", f.ID, f.Layout.Hash),
			ObjectKey: derivedUUID("oxicloud-legacy-import/object/v1", f.Layout.Hash), MIME: mime,
			Size: f.Layout.Size, Layout: f.Layout}
		if f.Trashed {
			at := f.UpdatedAt
			node.TrashedAt = &at
		}
		nodes = append(nodes, node)
	}
	slices.SortFunc(nodes, func(a, b PlannedNode) int { return strings.Compare(a.ID, b.ID) })
	for i := range nodes {
		p.nodes[nodes[i].ID] = &nodes[i]
	}
	p.plan.Nodes = append(p.plan.Nodes, nodes...)
	p.plan.Files = len(nodes)
	return nil
}

func validLayout(l legacy.Layout) bool {
	return l.Hash != "" && l.Size >= 0
}

func (p *planner) planGrants() error {
	type key struct {
		node, subject string
	}
	best := map[key]*PlannedGrant{}
	add := func(g PlannedGrant, legacyID string, level int) {
		k := key{g.NodeID, legacyID}
		if best[k] == nil || better(level, &g, best[k]) {
			best[k] = &g
		}
	}
	for _, g := range p.ex.Grants {
		if g.SubjectType == "token" {
			continue
		}
		level, ok := levelOf(g.Role)
		if !ok {
			return fmt.Errorf("%w: grant %s has unknown role %q", ErrPlan, g.ID, g.Role)
		}
		if g.SubjectType != "user" && g.SubjectType != "group" {
			return fmt.Errorf("%w: grant %s has subject type %q", ErrPlan, g.ID, g.SubjectType)
		}
		if err := uuidID("grant", g.ID); err != nil {
			return err
		}
		node := g.ResourceID
		if g.Resource == "drive" {
			node = p.roots[g.ResourceID]
		} else if g.Resource != "folder" && g.Resource != "file" {
			return fmt.Errorf("%w: grant %s has resource type %q", ErrPlan, g.ID, g.Resource)
		}
		if p.nodes[node] == nil {
			p.warn("skipped grant %s on missing resource %s", g.ID, g.ResourceID)
			continue
		}
		pg := PlannedGrant{ID: g.ID, NodeID: node, Level: level, GrantedAt: g.GrantedAt, ExpiresAt: g.ExpiresAt}
		switch g.SubjectType {
		case "user":
			if _, ok := p.users[g.SubjectID]; !ok {
				p.warn("skipped grant %s to missing user %s", g.ID, g.SubjectID)
				continue
			}
			pg.UserID = &g.SubjectID
		case "group":
			if _, ok := p.groups[g.SubjectID]; !ok {
				p.warn("skipped grant %s to virtual group %s", g.ID, g.SubjectID)
				continue
			}
			pg.GroupID = &g.SubjectID
		}
		if g.GrantedBy != nil {
			if _, ok := p.users[*g.GrantedBy]; !ok {
				p.warn("grant %s granter %s is missing; recorded without one", g.ID, *g.GrantedBy)
				pg.GrantedBy = nil
			} else {
				pg.GrantedBy = g.GrantedBy
			}
		}
		add(pg, g.SubjectID, level)
	}
	for _, d := range p.drives {
		if d.Kind != "personal" || d.DefaultFor == nil {
			continue
		}
		k := key{d.RootID, *d.DefaultFor}
		if best[k] == nil {
			best[k] = &PlannedGrant{ID: derivedUUID("oxicloud-legacy-import/grant/v1", d.ID), NodeID: d.RootID,
				UserID: d.DefaultFor, Level: 3, GrantedAt: d.CreatedAt}
		} else if best[k].Level < 3 {
			p.warn("raised grant %s so the owner of personal drive %s keeps level 3", best[k].ID, d.ID)
			best[k].Level = 3
		}
		d.OwnerGranted = best[k].Level == 3
	}
	for _, d := range p.drives {
		if d.Kind == "shared" && !p.hasOwner(d.RootID) {
			p.warn("shared drive %s has no owner-level grant", d.ID)
		}
	}
	for _, g := range best {
		p.plan.Grants = append(p.plan.Grants, *g)
	}
	slices.SortFunc(p.plan.Grants, func(a, b PlannedGrant) int { return strings.Compare(a.ID, b.ID) })
	return nil
}

// better orders grants on one node and subject: highest level, then the
// latest expiry, because the union of legacy grants is what the user had.
func better(level int, candidate, current *PlannedGrant) bool {
	if level != current.Level {
		return level > current.Level
	}
	return later(candidate.ExpiresAt, current.ExpiresAt)
}

func later(a, b *time.Time) bool {
	if a == nil {
		return b != nil
	}
	if b == nil {
		return false
	}
	return a.After(*b)
}

func (p *planner) hasOwner(root string) bool {
	for _, g := range p.ex.Grants {
		if g.Role == "owner" && (g.ResourceID == root || g.Resource == "drive" && p.roots[g.ResourceID] == root) {
			return true
		}
	}
	return false
}

func levelOf(role string) (int, bool) {
	switch role {
	case "viewer", "commenter":
		return 1, true
	case "contributor", "editor":
		return 2, true
	case "owner":
		return 3, true
	}
	return 0, false
}

func (p *planner) planLinks() error {
	for _, s := range p.ex.Shares {
		if err := uuidID("share", s.ID); err != nil {
			return err
		}
		if s.ItemType != "file" && s.ItemType != "folder" {
			return fmt.Errorf("%w: share %s has item type %q", ErrPlan, s.ID, s.ItemType)
		}
		node := p.nodes[s.ItemID]
		creator := s.CreatedBy
		if _, ok := p.users[creator]; !ok {
			if node != nil {
				creator = node.OwnerID
			} else {
				creator = p.plan.ServerOwner
			}
			p.warn("share %s creator %s is missing; attributed to %s", s.ID, s.CreatedBy, creator)
		}
		link := PlannedLink{ID: s.ID, Token: s.Token, ItemID: s.ItemID, ItemType: s.ItemType, CreatorID: creator,
			CreatedAt: time.Unix(s.CreatedAt, 0).UTC(), ExpiresAt: s.ExpiresAt, Revoked: !s.HasGrant,
			AccessCount: valueOrZero(s.AccessCount), MaxDownloads: s.MaxDownloads, DownloadCount: valueOrZero(s.DownloadCount)}
		if node != nil {
			link.DriveID = node.DriveID
		} else {
			link.Revoked = true
			p.warn("share %s points at missing item %s; revoked", s.ID, s.ItemID)
		}
		if s.ItemName != nil && len(*s.ItemName) >= 1 && len(*s.ItemName) <= 1024 {
			link.Label = s.ItemName
		}
		if s.MaxDownloads != nil && (*s.MaxDownloads < 1 || *s.MaxDownloads > 4294967295) {
			link.Revoked = true
			p.warn("share %s max_downloads %d is outside the target range; revoked", s.ID, *s.MaxDownloads)
		}
		if len(s.Token) < 16 || len(s.Token) > 128 {
			link.Revoked = true
			p.warn("share %s token length %d is outside the target range; revoked", s.ID, len(s.Token))
		}
		if s.PasswordHash != nil {
			packed, err := legacy.PackGoPassword(*s.PasswordHash, legacy.GoLinkPasswordParams)
			if err != nil {
				link.Revoked = true
				p.warn("share %s password uses parameters the target cannot verify; revoked, not stripped", s.ID)
			} else {
				link.PasswordHash = packed
			}
		}
		p.plan.Links = append(p.plan.Links, link)
	}
	slices.SortFunc(p.plan.Links, func(a, b PlannedLink) int { return strings.Compare(a.ID, b.ID) })
	return nil
}

func valueOrZero(v *int64) int64 {
	if v == nil {
		return 0
	}
	return *v
}

func (p *planner) planQuotas() error {
	driveUsed := map[string]int64{}
	userUsed := map[string]int64{}
	var total int64
	for _, n := range p.plan.Nodes {
		if n.Kind != "file" {
			continue
		}
		driveUsed[n.DriveID] += n.Size
		userUsed[n.OwnerID] += n.Size
		total += n.Size
	}
	for i := range p.plan.Drives {
		d := &p.plan.Drives[i]
		d.Used = driveUsed[d.ID]
		p.plan.DriveQuota = append(p.plan.DriveQuota, PlannedQuota{ID: d.ID, Used: d.Used, Quota: d.Quota, LegacyUsed: d.LegacyUsed})
		if d.LegacyUsed != nil && *d.LegacyUsed != d.Used {
			p.warn("drive %s legacy used_bytes %d differs from the %d bytes imported", d.ID, *d.LegacyUsed, d.Used)
		}
	}
	for _, u := range p.plan.Users {
		p.plan.UserQuota = append(p.plan.UserQuota, PlannedQuota{ID: u.ID, Used: userUsed[u.ID], Quota: DefaultQuota})
	}
	p.plan.Bytes = total
	return nil
}
