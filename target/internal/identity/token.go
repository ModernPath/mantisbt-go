package identity

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"time"
)

// Operation is an action a personal API token may be scoped to.
type Operation string

const (
	OperationIssueRead   Operation = "issue-read"
	OperationIssueReport Operation = "issue-report"
)

// TokenOperations lists every operation a token may carry, in display order.
var TokenOperations = []Operation{OperationIssueRead, OperationIssueReport}

const maxTokenName = 128

var (
	ErrTokenNotFound     = errors.New("API token not found")
	ErrTokenNameTaken    = errors.New("API token name already used")
	ErrTokenStore        = errors.New("API token store unavailable")
	ErrUnauthenticated   = errors.New("valid API token required")
	ErrAccountDisabled   = errors.New("account disabled")
	ErrAccountProtected  = errors.New("account is protected")
	ErrInsufficientScope = errors.New("insufficient_scope")
)

// InvalidTokenRequest is a create request refused as malformed (HTTP 400).
type InvalidTokenRequest struct{ Reason string }

func (e InvalidTokenRequest) Error() string { return e.Reason }

// TokenScope is the project set and operations a token may be used for.
type TokenScope struct {
	Projects   []string
	Operations []Operation
}

// Token is the stored metadata of a personal API token. It never holds the value.
type Token struct {
	ID         string
	OwnerID    string
	Name       string
	Scope      TokenScope
	ExpiresAt  *time.Time
	CreatedAt  time.Time
	LastUsedAt *time.Time
}

// StoredToken is a token row with the SHA-256 digest of its value.
type StoredToken struct {
	Token
	Digest [sha256.Size]byte
}

// TokenStore persists API token metadata and digests.
type TokenStore interface {
	// Insert returns ErrTokenNameTaken when the owner already has the name.
	Insert(context.Context, StoredToken) error
	// List returns the owner's tokens: used first by latest use, then unused by creation.
	List(ctx context.Context, owner string) ([]Token, error)
	// Lookup returns ErrTokenNotFound for an unknown digest.
	Lookup(ctx context.Context, digest [sha256.Size]byte) (Token, error)
	Touch(ctx context.Context, id string, at time.Time) error
	// Delete returns ErrTokenNotFound unless the owner has the token.
	Delete(ctx context.Context, owner, id string) (Token, error)
}

// ProjectRef is a project an owner can currently see.
type ProjectRef struct{ ID, Name string }

// ProjectDirectory lists the projects an actor can currently see. The
// composition root wires it to Projects (EC-1).
type ProjectDirectory interface {
	Visible(ctx context.Context, actor string) ([]ProjectRef, error)
}

// ExpiryChoice is the requested expiry. Set=false asks for the route default;
// Set with a nil At asks for no expiry.
type ExpiryChoice struct {
	Set bool
	At  *time.Time
}

// CreateRequest is a token creation by the owner. Presenting is the Bearer
// token of a native create and nil on the settings page.
type CreateRequest struct {
	Owner      string
	Name       string
	Projects   []string
	Operations []string
	Expiry     ExpiryChoice
	Presenting *Token
}

// Issued is a created token with its plain value, returned only to the creator.
type Issued struct {
	Token Token
	Value string
}

// Principal is the authenticated owner of a native request.
type Principal struct {
	Token    Token
	Username string
}

// TokenService owns personal API token issue, listing, revocation and use.
type TokenService struct {
	accounts *Service
	store    TokenStore
	projects ProjectDirectory
	random   io.Reader
}

func NewTokenService(accounts *Service, store TokenStore, projects ProjectDirectory, random io.Reader) *TokenService {
	return &TokenService{accounts: accounts, store: store, projects: projects, random: random}
}

var errNotImplemented = errors.New("not implemented")

func (s *TokenService) Protected(owner string) bool { return false }

func (s *TokenService) Projects(ctx context.Context, owner string) ([]ProjectRef, error) {
	return nil, errNotImplemented
}

func (s *TokenService) List(ctx context.Context, owner string) ([]Token, error) {
	return nil, errNotImplemented
}

func (s *TokenService) Create(ctx context.Context, request CreateRequest) (Issued, error) {
	return Issued{}, errNotImplemented
}

func (s *TokenService) Revoke(ctx context.Context, owner, id string) (Token, error) {
	return Token{}, errNotImplemented
}

func (s *TokenService) Authenticate(ctx context.Context, value string) (Principal, error) {
	return Principal{}, errNotImplemented
}
