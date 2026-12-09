package contract

type (
	UserID    string
	SessionID string
	DriveID   string
	FolderID  string
	FileID    string
	VersionID string
)

type PrincipalKind string

const (
	InternalUser PrincipalKind = "internal_user"
	ExternalUser PrincipalKind = "external_user"
)

// Principal is resolved from server-side session state. Resource permission
// and current session validity are checked in the service's SQL transaction.
type Principal struct {
	UserID    UserID
	SessionID SessionID
	Kind      PrincipalKind
	Scopes    []string
}

type Version struct {
	ID        VersionID
	FileID    FileID
	Object    ObjectRef
	SizeBytes int64
	MIMEType  string
}

func (id VersionID) ETag() string {
	return "\"v-" + string(id) + "\""
}
