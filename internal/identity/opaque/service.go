package opaque

import (
	"context"
	"encoding/hex"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/download"
	"github.com/AtalayaLabs/OxiCloud/internal/identity/dpop"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
	pake "github.com/bytemare/opaque"
)

var (
	ErrDisabled    = errors.New("OPAQUE is disabled")
	ErrInvalid     = errors.New("invalid OPAQUE request")
	ErrState       = errors.New("OPAQUE registration exchange unavailable")
	ErrCredentials = errors.New("invalid credentials")
	ErrBusy        = errors.New("OPAQUE exchange capacity reached")
)

const (
	exchangeTTL   = 60 * time.Second
	exchangeLimit = 10_000
)

// Envelope is the opaque-ke v3 registration upload persisted without rewriting.
type Envelope struct {
	User     contract.UserID
	Revision string
	Record   []byte
	KSF      *KSF
}

type Session struct {
	Principal            contract.Principal
	Token, Refresh, CSRF string
	Expires              time.Time
}

type Store interface {
	Lookup(context.Context, string) (Envelope, error)
	BeginRegistration(context.Context, contract.Principal) error
	FinishRegistration(context.Context, contract.Principal, []byte, KSF) error
	IssueSession(context.Context, Envelope, *dpop.Thumbprint) (Session, error)
}

type exchange struct {
	envelope Envelope
	mac      []byte
	expires  time.Time
}

type Service struct {
	config    Config
	store     Store
	server    *pake.Server
	fake      *pake.ClientRecord
	mu        sync.Mutex
	exchanges map[string]exchange
	pruneAt   time.Time
}

func New(config Config, store Store) (*Service, error) {
	if config.Mode != Off && config.Mode != Migrate && config.Mode != OpaqueOnly {
		return nil, errors.New("invalid OPAQUE mode")
	}
	s := &Service{config: config, store: store}
	if config.Mode == Off {
		return s, nil
	}
	if store == nil || len(config.setup) != 128 || !config.KSF.valid() {
		return nil, errors.New("incomplete OPAQUE configuration")
	}
	cfg := pake.DefaultConfiguration()
	server, err := cfg.Server()
	if err != nil {
		return nil, err
	}
	// opaque-ke v3 ServerSetup is OPRF seed, server scalar, and dummy scalar.
	setup := config.setup
	key, err := server.Deserialize.DecodePrivateKey(setup[64:96])
	if err != nil {
		return nil, errors.New("invalid OPAQUE server scalar")
	}
	dummyKey, err := server.Deserialize.DecodePrivateKey(setup[96:])
	if err != nil {
		return nil, errors.New("invalid OPAQUE dummy scalar")
	}
	group := cfg.AKE.Group()
	pub := group.Base().Multiply(key).Encode()
	if err := server.SetKeyMaterial(&pake.ServerKeyMaterial{PrivateKey: key, PublicKeyBytes: pub, OPRFGlobalSeed: append([]byte(nil), setup[:64]...)}); err != nil {
		return nil, errors.New("invalid OPAQUE server key material")
	}
	s.fake, err = cfg.GetFakeRecord([]byte("dummy"))
	if err != nil {
		return nil, errors.New("could not initialize OPAQUE dummy record")
	}
	s.fake.ClientPublicKey = group.Base().Multiply(dummyKey)
	dummyKey.Zero()
	s.config.setup = nil
	s.server = server
	s.exchanges = make(map[string]exchange)
	return s, nil
}

func (s *Service) Mode() Mode { return s.config.Mode }

// ValidateImportedRecord checks the serialized registration and metadata.
// Only a completed login can confirm that a record matches this setup.
func (s *Service) ValidateImportedRecord(record []byte, version int, ksf *KSF) error {
	if s.Mode() == Off {
		return ErrDisabled
	}
	if version != Suite || ksf != nil && !ksf.valid() {
		return ErrInvalid
	}
	if _, err := s.server.Deserialize.RegistrationRecord(record); err != nil {
		return ErrInvalid
	}
	return nil
}

func (s *Service) Lookup(ctx context.Context, identifier string) (bool, *KSF, error) {
	if s.Mode() == Off {
		return false, nil, ErrDisabled
	}
	identifier, err := validIdentifier(identifier)
	if err != nil {
		return false, nil, err
	}
	record, err := s.store.Lookup(ctx, identifier)
	return record.User != "", record.KSF, err
}

func (s *Service) RegisterStart(ctx context.Context, p contract.Principal, request []byte) ([]byte, error) {
	if s.Mode() == Off {
		return nil, ErrDisabled
	}
	id, err := userBytes(p.UserID)
	if err != nil {
		return nil, ErrInvalid
	}
	reg, err := s.server.Deserialize.RegistrationRequest(request)
	if err != nil {
		return nil, ErrInvalid
	}
	response, err := s.server.RegistrationResponse(reg, id, nil)
	if err != nil {
		return nil, ErrInvalid
	}
	if err := s.store.BeginRegistration(ctx, p); err != nil {
		return nil, err
	}
	return response.Serialize(), nil
}

func (s *Service) RegisterFinish(ctx context.Context, p contract.Principal, record []byte, version int, memory, iterations, parallelism *uint32) error {
	if s.Mode() == Off {
		return ErrDisabled
	}
	ksf := s.config.KSF
	if memory != nil {
		ksf.Memory = *memory
	}
	if iterations != nil {
		ksf.Iterations = *iterations
	}
	if parallelism != nil {
		ksf.Parallelism = *parallelism
	}
	if ksf != s.config.KSF || s.ValidateImportedRecord(record, version, &ksf) != nil {
		// The stored state is single-use even for a rejected finish.
		record = nil
	}
	return s.store.FinishRegistration(ctx, p, record, ksf)
}

func (s *Service) LoginStart(ctx context.Context, identifier string, request []byte) (string, []byte, error) {
	if s.Mode() == Off {
		return "", nil, ErrDisabled
	}
	identifier, err := validIdentifier(identifier)
	if err != nil {
		return "", nil, err
	}
	ke1, err := s.server.Deserialize.KE1(request)
	if err != nil {
		return "", nil, ErrInvalid
	}
	envelope, err := s.store.Lookup(ctx, identifier)
	if err != nil {
		return "", nil, err
	}
	record := *s.fake
	record.CredentialIdentifier = []byte(identifier)
	if envelope.User != "" {
		id, err := userBytes(envelope.User)
		if err != nil {
			return "", nil, err
		}
		parsed, err := s.server.Deserialize.RegistrationRecord(envelope.Record)
		if err != nil {
			envelope = Envelope{}
		} else {
			record.RegistrationRecord = parsed
			record.CredentialIdentifier = id
		}
	}
	ke2, output, err := s.server.GenerateKE2(ke1, &record)
	if err != nil {
		return "", nil, ErrInvalid
	}
	clear(output.SessionSecret)
	now := time.Now()
	id := download.NewID()
	s.mu.Lock()
	defer s.mu.Unlock()
	if !now.Before(s.pruneAt) {
		for key, current := range s.exchanges {
			if !now.Before(current.expires) {
				clear(current.mac)
				delete(s.exchanges, key)
			}
		}
		s.pruneAt = now.Add(time.Second)
	}
	if len(s.exchanges) >= exchangeLimit {
		clear(output.ClientMAC)
		return "", nil, ErrBusy
	}
	s.exchanges[id] = exchange{envelope: envelope, mac: output.ClientMAC, expires: now.Add(exchangeTTL)}
	return id, ke2.Serialize(), nil
}

func (s *Service) LoginFinish(ctx context.Context, id string, request []byte, binding *dpop.Thumbprint) (Session, error) {
	if s.Mode() == Off {
		return Session{}, ErrDisabled
	}
	s.mu.Lock()
	current, found := s.exchanges[id]
	delete(s.exchanges, id)
	s.mu.Unlock()
	if !found {
		return Session{}, ErrCredentials
	}
	defer clear(current.mac)
	if !time.Now().Before(current.expires) {
		return Session{}, ErrCredentials
	}
	ke3, err := s.server.Deserialize.KE3(request)
	if err != nil || s.server.LoginFinish(ke3, current.mac) != nil || current.envelope.User == "" {
		return Session{}, ErrCredentials
	}
	return s.store.IssueSession(ctx, current.envelope, binding)
}

func validIdentifier(value string) (string, error) {
	value = strings.TrimSpace(value)
	if len(value) == 0 || len(value) > 254 || strings.ContainsRune(value, 0) {
		return "", ErrInvalid
	}
	return value, nil
}

func userBytes(user contract.UserID) ([]byte, error) {
	if !upload.IsUUID(string(user)) {
		return nil, ErrInvalid
	}
	return hex.DecodeString(strings.ReplaceAll(string(user), "-", ""))
}
