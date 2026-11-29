package store

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// AWSCredential says how Yumdrake signs in to an AWS account. Method "role"
// uses RoleARN (and ExternalID when set); method "key" uses AccessKeyID and a
// secret access key that is stored only as ciphertext, outside this struct.
// The API shows AccessKeyID by its last 4 characters only.
type AWSCredential struct {
	Method, RoleARN, ExternalID string // Method: "role" | "key"
	AccessKeyID                 string
}

// AWSAccount is a connected AWS account. Discovery is read-only and is used by
// the orchestrator; Deploy is used by the runner. No secret is part of it.
type AWSAccount struct {
	ID                int64
	Name, AccountID   string
	Discovery, Deploy AWSCredential
	CreatedAt         time.Time
	// Version starts at 1 and grows with every edit; an edit must name the
	// version it read (see UpdateAWSAccount).
	Version int64
}

// SecretChange says what an update does to one stored secret. The zero value
// keeps it: the column is not part of the statement. Set with a nil Ciphertext
// stores NULL (a credential that no longer has a secret).
type SecretChange struct {
	Set        bool
	Ciphertext []byte
}

const awsAccountColumns = `id, name, account_id,
	discovery_method, discovery_role_arn, discovery_external_id, discovery_access_key_id,
	deploy_method, deploy_role_arn, deploy_external_id, deploy_access_key_id, created_at, version`

func scanAWSAccount(row interface{ Scan(...any) error }) (AWSAccount, error) {
	var a AWSAccount
	err := row.Scan(&a.ID, &a.Name, &a.AccountID,
		&a.Discovery.Method, &a.Discovery.RoleARN, &a.Discovery.ExternalID, &a.Discovery.AccessKeyID,
		&a.Deploy.Method, &a.Deploy.RoleARN, &a.Deploy.ExternalID, &a.Deploy.AccessKeyID, &a.CreatedAt, &a.Version)
	return a, err
}

// The four statements of UpdateAWSAccount, one per combination of secrets that
// change. They are constants so that no SQL is built around the deploy secret
// column (see internal/awsx/boundary_test.go). $1 is the row id, $2 the
// expected version, $3..$12 the credential fields.
const (
	updateAWSKeepBoth = `UPDATE aws_accounts SET name = $3,
		discovery_method = $4, discovery_role_arn = $5, discovery_external_id = $6, discovery_access_key_id = $7,
		deploy_method = $8, deploy_role_arn = $9, deploy_external_id = $10, deploy_access_key_id = $11,
		version = version + 1
		WHERE id = $1 AND version = $2 RETURNING `
	updateAWSSetDiscovery = `UPDATE aws_accounts SET name = $3,
		discovery_method = $4, discovery_role_arn = $5, discovery_external_id = $6, discovery_access_key_id = $7,
		deploy_method = $8, deploy_role_arn = $9, deploy_external_id = $10, deploy_access_key_id = $11,
		discovery_secret_ciphertext = $12, version = version + 1
		WHERE id = $1 AND version = $2 RETURNING `
	updateAWSSetDeploy = `UPDATE aws_accounts SET name = $3,
		discovery_method = $4, discovery_role_arn = $5, discovery_external_id = $6, discovery_access_key_id = $7,
		deploy_method = $8, deploy_role_arn = $9, deploy_external_id = $10, deploy_access_key_id = $11,
		deploy_secret_ciphertext = $12, version = version + 1
		WHERE id = $1 AND version = $2 RETURNING `
	updateAWSSetBoth = `UPDATE aws_accounts SET name = $3,
		discovery_method = $4, discovery_role_arn = $5, discovery_external_id = $6, discovery_access_key_id = $7,
		deploy_method = $8, deploy_role_arn = $9, deploy_external_id = $10, deploy_access_key_id = $11,
		discovery_secret_ciphertext = $12, deploy_secret_ciphertext = $13, version = version + 1
		WHERE id = $1 AND version = $2 RETURNING `
)

// UpdateAWSAccount changes the name and the credentials of the account with
// a.ID, provided its version is still expectedVersion, and bumps the version.
// The account id is never changed. A secret is replaced only when its
// SecretChange says so. It returns ErrNotFound when no row has the id,
// ErrStale when the row has another version, ErrDuplicate for a name already
// taken and ErrInvalid when a credential breaks the rules of its method.
func UpdateAWSAccount(ctx context.Context, db DBTX, a AWSAccount, expectedVersion int64, discoverySecret, deploySecret SecretChange) (AWSAccount, error) {
	args := []any{a.ID, expectedVersion, a.Name,
		a.Discovery.Method, a.Discovery.RoleARN, a.Discovery.ExternalID, a.Discovery.AccessKeyID,
		a.Deploy.Method, a.Deploy.RoleARN, a.Deploy.ExternalID, a.Deploy.AccessKeyID}
	var query string
	switch {
	case discoverySecret.Set && deploySecret.Set:
		query, args = updateAWSSetBoth, append(args, discoverySecret.Ciphertext, deploySecret.Ciphertext)
	case discoverySecret.Set:
		query, args = updateAWSSetDiscovery, append(args, discoverySecret.Ciphertext)
	case deploySecret.Set:
		query, args = updateAWSSetDeploy, append(args, deploySecret.Ciphertext)
	default:
		query = updateAWSKeepBoth
	}
	updated, err := scanAWSAccount(db.QueryRow(ctx, query+awsAccountColumns, args...))
	if err == nil {
		return updated, nil
	}
	err = mapError(err)
	if !errors.Is(err, ErrNotFound) {
		return AWSAccount{}, fmt.Errorf("update aws account: %w", err)
	}
	// No row matched: either the id is unknown or the version is not current.
	var current int64
	if err := db.QueryRow(ctx, "SELECT version FROM aws_accounts WHERE id = $1", a.ID).Scan(&current); err != nil {
		return AWSAccount{}, fmt.Errorf("update aws account: %w", mapError(err))
	}
	return AWSAccount{}, fmt.Errorf("update aws account: %w", ErrStale)
}

// CreateAWSAccount stores an account with the already-encrypted secret access
// keys of its credentials (nil for the role method). It returns ErrDuplicate
// when the name or the account id is taken and ErrInvalid when a credential
// breaks the rules of its method.
func CreateAWSAccount(ctx context.Context, db DBTX, a AWSAccount, discoverySecret, deploySecret []byte) (AWSAccount, error) {
	row := db.QueryRow(ctx,
		`INSERT INTO aws_accounts (name, account_id,
			discovery_method, discovery_role_arn, discovery_external_id, discovery_access_key_id, discovery_secret_ciphertext,
			deploy_method, deploy_role_arn, deploy_external_id, deploy_access_key_id, deploy_secret_ciphertext)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12) RETURNING `+awsAccountColumns,
		a.Name, a.AccountID,
		a.Discovery.Method, a.Discovery.RoleARN, a.Discovery.ExternalID, a.Discovery.AccessKeyID, discoverySecret,
		a.Deploy.Method, a.Deploy.RoleARN, a.Deploy.ExternalID, a.Deploy.AccessKeyID, deploySecret)
	created, err := scanAWSAccount(row)
	if err != nil {
		return AWSAccount{}, fmt.Errorf("create aws account: %w", mapError(err))
	}
	return created, nil
}

// ListAWSAccounts returns all accounts ordered by name, without secrets.
func ListAWSAccounts(ctx context.Context, db DBTX) ([]AWSAccount, error) {
	rows, err := db.Query(ctx, "SELECT "+awsAccountColumns+" FROM aws_accounts ORDER BY name")
	if err != nil {
		return nil, fmt.Errorf("list aws accounts: %w", err)
	}
	defer rows.Close()
	var out []AWSAccount
	for rows.Next() {
		a, err := scanAWSAccount(rows)
		if err != nil {
			return nil, fmt.Errorf("scan aws account: %w", err)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list aws accounts: %w", err)
	}
	return out, nil
}

// AWSAccountByID returns the account with that row id, or ErrNotFound.
func AWSAccountByID(ctx context.Context, db DBTX, id int64) (AWSAccount, error) {
	a, err := scanAWSAccount(db.QueryRow(ctx, "SELECT "+awsAccountColumns+" FROM aws_accounts WHERE id = $1", id))
	if err != nil {
		return AWSAccount{}, fmt.Errorf("get aws account: %w", mapError(err))
	}
	return a, nil
}

// AWSAccountByAccountID returns the account with that 12-digit AWS account id,
// or ErrNotFound.
func AWSAccountByAccountID(ctx context.Context, db DBTX, accountID string) (AWSAccount, error) {
	a, err := scanAWSAccount(db.QueryRow(ctx, "SELECT "+awsAccountColumns+" FROM aws_accounts WHERE account_id = $1", accountID))
	if err != nil {
		return AWSAccount{}, fmt.Errorf("get aws account: %w", mapError(err))
	}
	return a, nil
}

// DiscoverySecret returns the ciphertext of the discovery secret access key of
// the account (nil for the role method), or ErrNotFound.
//
// There is deliberately no counterpart for the deployment secret: it is read
// only inside internal/awsx/deploy, so that code which runs in the
// orchestrator cannot call it. See internal/awsx/boundary_test.go.
func DiscoverySecret(ctx context.Context, db DBTX, accountID string) ([]byte, error) {
	var secret []byte
	if err := db.QueryRow(ctx, "SELECT discovery_secret_ciphertext FROM aws_accounts WHERE account_id = $1", accountID).Scan(&secret); err != nil {
		return nil, fmt.Errorf("get aws secret: %w", mapError(err))
	}
	return secret, nil
}
