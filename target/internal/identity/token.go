package identity

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"mantisbtmodern.local/pilot/internal/id"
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
	if random == nil {
		random = rand.Reader
	}
	return &TokenService{accounts: accounts, store: store, projects: projects, random: random}
}

// Protected reports whether the account may not manage API tokens.
// SR-351-0 c:4cba73fc, SR-350-0 c:a02d36c7, SR-349-0 c:d643fb8b
func (s *TokenService) Protected(owner string) bool {
	account, exists := s.accounts.accounts[owner]
	return exists && account.Protected
}

// Projects lists the projects the owner can choose for a token now.
func (s *TokenService) Projects(ctx context.Context, owner string) ([]ProjectRef, error) {
	visible, err := s.projects.Visible(ctx, owner)
	if err != nil {
		return nil, ErrTokenStore
	}
	return visible, nil
}

// List returns only the owner's tokens, in the legacy order.
// SR-349-0 c:416c1ae4
func (s *TokenService) List(ctx context.Context, owner string) ([]Token, error) {
	tokens, err := s.store.List(ctx, owner)
	if err != nil {
		return nil, ErrTokenStore
	}
	return tokens, nil
}

// Create issues a token for the owner. The checks run in one fixed order and
// the first failing one decides (SR-351-0 c:f9b7f369).
func (s *TokenService) Create(ctx context.Context, request CreateRequest) (Issued, error) {
	profile, enabled := s.accounts.Profile(request.Owner)
	if !enabled {
		return Issued{}, ErrAccountDisabled
	}
	// SR-351-0 c:4cba73fc a protected account cannot create a token.
	if s.Protected(request.Owner) {
		return Issued{}, ErrAccountProtected
	}
	now := s.accounts.now().UTC()

	// (1) Malformed input: name length, unknown operation, project id, expiry.
	name := strings.TrimSpace(request.Name)
	if utf8.RuneCountInString(name) > maxTokenName || !utf8.ValidString(name) || strings.ContainsRune(name, 0) {
		return Issued{}, InvalidTokenRequest{"The token name must be at most 128 characters."} // SR-351-0 c:531b599c
	}
	operations, err := parseOperations(request.Operations)
	if err != nil {
		return Issued{}, err
	}
	chosenProjects, err := uniqueProjects(request.Projects)
	if err != nil {
		return Issued{}, err
	}
	// SR-351-0 c:f0baf098 an expiry must be later than the creation time.
	if request.Expiry.At != nil && !request.Expiry.At.After(now) {
		return Issued{}, InvalidTokenRequest{"The expiry must be later than now."}
	}

	// (2) A named project the owner cannot see now.
	visible, err := s.projects.Visible(ctx, request.Owner)
	if err != nil {
		return Issued{}, ErrTokenStore
	}
	visibleIDs := make([]string, 0, len(visible))
	for _, project := range visible {
		visibleIDs = append(visibleIDs, project.ID)
	}
	for _, project := range chosenProjects {
		if !slices.Contains(visibleIDs, project) {
			return Issued{}, InvalidTokenRequest{"A chosen project is not available."}
		}
	}

	// (3) Native only: nothing wider than the presenting token (SR-351-0 c:b067c685).
	expiry := request.Expiry.At
	if presenting := request.Presenting; presenting != nil {
		for _, project := range chosenProjects {
			if !slices.Contains(presenting.Scope.Projects, project) {
				return Issued{}, ErrInsufficientScope
			}
		}
		for _, operation := range operations {
			if !slices.Contains(presenting.Scope.Operations, operation) {
				return Issued{}, ErrInsufficientScope
			}
		}
		if !request.Expiry.Set {
			expiry = presenting.ExpiresAt
		}
		if presenting.ExpiresAt != nil && (expiry == nil || expiry.After(*presenting.ExpiresAt)) {
			return Issued{}, ErrInsufficientScope
		}
		if len(chosenProjects) == 0 {
			for _, project := range presenting.Scope.Projects {
				if slices.Contains(visibleIDs, project) {
					chosenProjects = append(chosenProjects, project)
				}
			}
		}
		if len(operations) == 0 {
			operations = slices.Clone(presenting.Scope.Operations)
		}
	} else {
		// Settings defaults, each part on its own (SR-351-0 c:f9b7f369).
		if len(chosenProjects) == 0 {
			chosenProjects = visibleIDs
		}
		if len(operations) == 0 {
			operations = slices.Clone(TokenOperations)
		}
	}

	// (4) An empty resulting project set.
	if len(chosenProjects) == 0 {
		return Issued{}, InvalidTokenRequest{"The token needs at least one project you can see."}
	}

	token := Token{OwnerID: request.Owner, Scope: TokenScope{Projects: chosenProjects, Operations: operations}, CreatedAt: now}
	if expiry != nil {
		at := expiry.UTC()
		token.ExpiresAt = &at
	}
	return s.insert(ctx, token, name, profile.Username)
}

// insert stores a new random value's digest, choosing the next free generated
// name when the name is blank (SR-351-0 c:531b599c c:40c9e9f8).
func (s *TokenService) insert(ctx context.Context, token Token, name, username string) (Issued, error) {
	generated := name == ""
	base := username + " created on " + token.CreatedAt.Format("2006-01-02 15:04") + " UTC"
	if generated && utf8.RuneCountInString(base) > maxTokenName {
		return Issued{}, InvalidTokenRequest{"The generated token name would be longer than 128 characters."}
	}
	suffix := 1
	for attempt := 0; attempt < 1000; attempt++ {
		if generated {
			existing, err := s.store.List(ctx, token.OwnerID)
			if err != nil {
				return Issued{}, ErrTokenStore
			}
			name = nextGeneratedName(base, existing, &suffix)
			if utf8.RuneCountInString(name) > maxTokenName {
				return Issued{}, InvalidTokenRequest{"The generated token name would be longer than 128 characters."}
			}
		}
		var secret [32]byte
		if _, err := io.ReadFull(s.random, secret[:]); err != nil {
			return Issued{}, ErrTokenStore
		}
		id, err := newUUID(s.random)
		if err != nil {
			return Issued{}, ErrTokenStore
		}
		value := base64.RawURLEncoding.EncodeToString(secret[:])
		token.ID, token.Name = id, name
		err = s.store.Insert(ctx, StoredToken{Token: token, Digest: sha256.Sum256([]byte(value))})
		switch {
		case err == nil:
			return Issued{Token: token, Value: value}, nil
		case errors.Is(err, ErrTokenNameTaken) && generated:
			continue // a concurrent create took the name; take the next one
		case errors.Is(err, ErrTokenNameTaken):
			return Issued{}, InvalidTokenRequest{"You already have an API token with this name."}
		default:
			return Issued{}, ErrTokenStore
		}
	}
	return Issued{}, ErrTokenStore
}

func nextGeneratedName(base string, existing []Token, suffix *int) string {
	taken := make(map[string]bool, len(existing))
	for _, token := range existing {
		taken[token.Name] = true
	}
	for ; ; *suffix++ {
		name := base
		if *suffix > 1 {
			name = base + " " + strconv.Itoa(*suffix)
		}
		if !taken[name] {
			return name
		}
	}
}

func parseOperations(raw []string) ([]Operation, error) {
	operations := make([]Operation, 0, len(raw))
	for _, value := range raw {
		operation := Operation(value)
		if !slices.Contains(TokenOperations, operation) {
			return nil, InvalidTokenRequest{"Unknown operation."}
		}
		if !slices.Contains(operations, operation) {
			operations = append(operations, operation)
		}
	}
	return operations, nil
}

func uniqueProjects(raw []string) ([]string, error) {
	projects := make([]string, 0, len(raw))
	for _, project := range raw {
		if !id.IsCanonical(project) {
			return nil, InvalidTokenRequest{"Invalid project id."}
		}
		if !slices.Contains(projects, project) {
			projects = append(projects, project)
		}
	}
	return projects, nil
}

// Revoke deletes one of the owner's tokens unless the owner is protected.
// SR-350-0 c:85773701 c:a02d36c7
func (s *TokenService) Revoke(ctx context.Context, owner, tokenID string) (Token, error) {
	if _, enabled := s.accounts.Profile(owner); !enabled {
		return Token{}, ErrAccountDisabled
	}
	if s.Protected(owner) {
		return Token{}, ErrAccountProtected
	}
	if !id.IsCanonical(tokenID) {
		return Token{}, ErrTokenNotFound
	}
	token, err := s.store.Delete(ctx, owner, tokenID)
	if errors.Is(err, ErrTokenNotFound) {
		return Token{}, ErrTokenNotFound
	}
	if err != nil {
		return Token{}, ErrTokenStore
	}
	return token, nil
}

// Authenticate resolves a presented value to its enabled owner and records
// the token's last use (SR-348-0).
func (s *TokenService) Authenticate(ctx context.Context, value string) (Principal, error) {
	if value == "" {
		return Principal{}, ErrUnauthenticated
	}
	token, err := s.store.Lookup(ctx, sha256.Sum256([]byte(value)))
	if errors.Is(err, ErrTokenNotFound) {
		return Principal{}, ErrUnauthenticated // SR-348-0 c:f2fcca51
	}
	if err != nil {
		return Principal{}, ErrTokenStore // SR-348-0 c:ab956601
	}
	now := s.accounts.now().UTC()
	// SR-348-0 c:5fc0bbd5 an expired token fails like an unknown one, without a write.
	if token.ExpiresAt != nil && !now.Before(*token.ExpiresAt) {
		return Principal{}, ErrUnauthenticated
	}
	// SR-348-0 c:f2fcca51 a disabled or removed account is refused without a write.
	profile, enabled := s.accounts.Profile(token.OwnerID)
	if !enabled {
		return Principal{}, ErrAccountDisabled
	}
	// SR-348-0 c:dc860e3a every authenticated request records last use.
	if err := s.store.Touch(ctx, token.ID, now); err != nil {
		return Principal{}, ErrTokenStore
	}
	token.LastUsedAt = &now
	return Principal{Token: token, Username: profile.Username}, nil
}

func newUUID(random io.Reader) (string, error) {
	var b [16]byte
	if _, err := io.ReadFull(random, b[:]); err != nil {
		return "", err
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}
