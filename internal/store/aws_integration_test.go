//go:build integration

package store

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestAWSAccountRoundTripStoresOnlyCiphertext(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	discoveryCipher := []byte{0x00, 0xfe, 'd', 'i', 's', 'c'}
	deployCipher := []byte{0x01, 0xff, 'd', 'e', 'p', 'l'}

	created, err := CreateAWSAccount(ctx, pool, AWSAccount{
		Name: "prod", AccountID: "123456789012",
		Discovery: AWSCredential{Method: "key", AccessKeyID: "AKIADISCOVERY00001234"},
		Deploy:    AWSCredential{Method: "role", RoleARN: "arn:aws:iam::123456789012:role/deploy", ExternalID: "ext-1"},
	}, discoveryCipher, nil)
	if err != nil {
		t.Fatalf("CreateAWSAccount: %v", err)
	}
	if created.ID == 0 || created.CreatedAt.IsZero() || created.Discovery.AccessKeyID != "AKIADISCOVERY00001234" || created.Deploy.RoleARN == "" {
		t.Fatalf("created = %+v", created)
	}

	// The role method stores no secret; the key method stores the ciphertext it was given.
	gotDiscovery, err := DiscoverySecret(ctx, pool, "123456789012")
	if err != nil || !bytes.Equal(gotDiscovery, discoveryCipher) {
		t.Fatalf("DiscoverySecret = %v, %v; want the ciphertext", gotDiscovery, err)
	}
	if got := deployCiphertext(t, pool, "123456789012"); got != nil {
		t.Fatalf("deploy ciphertext of a role account = %v; want nil", got)
	}

	// The same ciphertext columns are separate: a deploy key secret is not the discovery one.
	if _, err := CreateAWSAccount(ctx, pool, AWSAccount{
		Name: "dev", AccountID: "210987654321",
		Discovery: AWSCredential{Method: "role", RoleARN: "arn:aws:iam::210987654321:role/read"},
		Deploy:    AWSCredential{Method: "key", AccessKeyID: "AKIADEPLOY0000005678"},
	}, nil, deployCipher); err != nil {
		t.Fatalf("CreateAWSAccount dev: %v", err)
	}
	if got := deployCiphertext(t, pool, "210987654321"); !bytes.Equal(got, deployCipher) {
		t.Fatalf("deploy ciphertext = %v, want the one stored", got)
	}
	if got, err := DiscoverySecret(ctx, pool, "210987654321"); err != nil || got != nil {
		t.Fatalf("DiscoverySecret of a role account = %v, %v; want nil", got, err)
	}

	list, err := ListAWSAccounts(ctx, pool)
	if err != nil || len(list) != 2 || list[0].Name != "dev" || list[1].Name != "prod" {
		t.Fatalf("ListAWSAccounts = %+v, %v; want dev, prod by name", list, err)
	}
	byID, err := AWSAccountByAccountID(ctx, pool, "123456789012")
	if err != nil || byID.ID != created.ID || byID.Deploy.ExternalID != "ext-1" {
		t.Fatalf("AWSAccountByAccountID = %+v, %v", byID, err)
	}
	byKey, err := AWSAccountByID(ctx, pool, created.ID)
	if err != nil || byKey.AccountID != "123456789012" {
		t.Fatalf("AWSAccountByID = %+v, %v", byKey, err)
	}
	if _, err := AWSAccountByAccountID(ctx, pool, "999999999999"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown account error = %v, want ErrNotFound", err)
	}
	if _, err := DiscoverySecret(ctx, pool, "999999999999"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("DiscoverySecret of an unknown account = %v, want ErrNotFound", err)
	}

	// A key credential without its secret is refused by the database too.
	if _, err := CreateAWSAccount(ctx, pool, AWSAccount{
		Name: "broken", AccountID: "555555555555",
		Discovery: AWSCredential{Method: "key", AccessKeyID: "AKIA"}, Deploy: AWSCredential{Method: "role", RoleARN: "arn:aws:iam::555555555555:role/x"},
	}, nil, nil); !errors.Is(err, ErrInvalid) {
		t.Fatalf("key credential without a secret error = %v, want ErrInvalid", err)
	}
}

func TestDuplicateAccountIDIsErrDuplicate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	role := func(account string) AWSCredential {
		return AWSCredential{Method: "role", RoleARN: "arn:aws:iam::" + account + ":role/x"}
	}
	if _, err := CreateAWSAccount(ctx, pool, AWSAccount{Name: "one", AccountID: "111111111111", Discovery: role("111111111111"), Deploy: role("111111111111")}, nil, nil); err != nil {
		t.Fatalf("first create: %v", err)
	}
	same := func(name, account string) error {
		_, err := CreateAWSAccount(ctx, pool, AWSAccount{Name: name, AccountID: account, Discovery: role(account), Deploy: role(account)}, nil, nil)
		return err
	}
	if err := same("two", "111111111111"); !errors.Is(err, ErrDuplicate) {
		t.Errorf("same account id error = %v, want ErrDuplicate", err)
	}
	if err := same("one", "222222222222"); !errors.Is(err, ErrDuplicate) {
		t.Errorf("same name error = %v, want ErrDuplicate", err)
	}
	if err := same("three", "not-twelve"); !errors.Is(err, ErrInvalid) {
		t.Errorf("malformed account id error = %v, want ErrInvalid", err)
	}
}

// deployCiphertext reads the deploy column directly: the store has no reader
// for it on purpose (only internal/awsx/deploy reads it).
func deployCiphertext(t *testing.T, pool *pgxpool.Pool, accountID string) []byte {
	t.Helper()
	var ciphertext []byte
	if err := pool.QueryRow(context.Background(), "SELECT deploy_secret_ciphertext FROM aws_accounts WHERE account_id = $1", accountID).Scan(&ciphertext); err != nil {
		t.Fatalf("read the deploy ciphertext: %v", err)
	}
	return ciphertext
}

func newKeyAccount(t *testing.T, pool *pgxpool.Pool, name, accountID string) AWSAccount {
	t.Helper()
	created, err := CreateAWSAccount(context.Background(), pool, AWSAccount{
		Name: name, AccountID: accountID,
		Discovery: AWSCredential{Method: "key", AccessKeyID: "AKIADISCOVERY00001234"},
		Deploy:    AWSCredential{Method: "key", AccessKeyID: "AKIADEPLOY0000005678"},
	}, []byte{0x01, 'd'}, []byte{0x02, 'p'})
	if err != nil {
		t.Fatalf("CreateAWSAccount: %v", err)
	}
	return created
}

func TestUpdateAWSAccountBumpsVersionAndKeepsUnsetSecret(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	created := newKeyAccount(t, pool, "prod", "123456789012")
	if created.Version != 1 {
		t.Fatalf("new account version = %d, want 1", created.Version)
	}
	before, err := DiscoverySecret(ctx, pool, "123456789012")
	if err != nil {
		t.Fatal(err)
	}
	beforeDeploy := deployCiphertext(t, pool, "123456789012")

	edited := created
	edited.Name = "production"
	updated, err := UpdateAWSAccount(ctx, pool, edited, 1, SecretChange{}, SecretChange{})
	if err != nil {
		t.Fatalf("UpdateAWSAccount: %v", err)
	}
	if updated.Version != 2 || updated.Name != "production" {
		t.Fatalf("updated = %+v, want version 2 and the new name", updated)
	}
	after, err := DiscoverySecret(ctx, pool, "123456789012")
	if err != nil || !bytes.Equal(after, before) {
		t.Fatalf("discovery secret = %x, %v; want it untouched (%x)", after, err, before)
	}
	if got := deployCiphertext(t, pool, "123456789012"); !bytes.Equal(got, beforeDeploy) {
		t.Fatalf("deploy secret = %x, want it untouched (%x)", got, beforeDeploy)
	}

	// Setting one secret replaces only that one; Set with nil writes NULL.
	replaced := updated
	replaced.Deploy = AWSCredential{Method: "role", RoleARN: "arn:aws:iam::123456789012:role/deploy"}
	if _, err := UpdateAWSAccount(ctx, pool, replaced, 2, SecretChange{Set: true, Ciphertext: []byte{0x09}}, SecretChange{Set: true}); err != nil {
		t.Fatalf("UpdateAWSAccount with secrets: %v", err)
	}
	if got, _ := DiscoverySecret(ctx, pool, "123456789012"); !bytes.Equal(got, []byte{0x09}) {
		t.Fatalf("discovery secret = %x, want the new one", got)
	}
	if got := deployCiphertext(t, pool, "123456789012"); got != nil {
		t.Fatalf("deploy secret = %x, want NULL", got)
	}
}

func TestUpdateAWSAccountWithStaleVersionIsStale(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		version int64
		edit    func(created AWSAccount) AWSAccount
		wantErr error
		// verify runs after the call; updated is the returned row (zero on error).
		verify func(t *testing.T, pool *pgxpool.Pool, created, updated AWSAccount)
	}{
		{
			name:    "a stale version is refused and the row stays unchanged",
			version: 7,
			edit: func(created AWSAccount) AWSAccount {
				created.Name = "other"
				return created
			},
			wantErr: ErrStale,
			verify: func(t *testing.T, pool *pgxpool.Pool, created, _ AWSAccount) {
				got, err := AWSAccountByID(context.Background(), pool, created.ID)
				if err != nil || got.Name != "prod" || got.Version != 1 {
					t.Fatalf("row = %+v, %v; want it unchanged", got, err)
				}
			},
		},
		{
			name:    "an unknown id is not found",
			version: 1,
			edit: func(AWSAccount) AWSAccount {
				return AWSAccount{ID: 987654, Name: "x", Discovery: AWSCredential{Method: "role", RoleARN: "r"}, Deploy: AWSCredential{Method: "role", RoleARN: "r"}}
			},
			wantErr: ErrNotFound,
		},
		{
			name:    "the account id is never changed",
			version: 1,
			edit: func(created AWSAccount) AWSAccount {
				created.AccountID = "999999999999"
				return created
			},
			verify: func(t *testing.T, _ *pgxpool.Pool, _, updated AWSAccount) {
				if updated.AccountID != "123456789012" {
					t.Fatalf("account id = %s, want the original", updated.AccountID)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := newPool(t)
			created := newKeyAccount(t, pool, "prod", "123456789012")
			updated, err := UpdateAWSAccount(context.Background(), pool, tc.edit(created), tc.version, SecretChange{}, SecretChange{})
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("error = %v, want %v", err, tc.wantErr)
				}
			} else if err != nil {
				t.Fatalf("UpdateAWSAccount: %v", err)
			}
			if tc.verify != nil {
				tc.verify(t, pool, created, updated)
			}
		})
	}
}
