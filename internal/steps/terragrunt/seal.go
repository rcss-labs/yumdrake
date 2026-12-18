package terragrunt

import (
	"bufio"
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"unicode"

	"github.com/rcss-labs/yumdrake/internal/secrets"
	"github.com/rcss-labs/yumdrake/internal/steps/runcode"
	"github.com/rcss-labs/yumdrake/internal/workspace"
)

// KeyPurpose is the cipher purpose the leg's plan key is wrapped for.
const KeyPurpose = "terragrunt-plan-key"

// Sealed file format. The task scripts write every file as
//
//	line 1: the IV, 32 lower-case hex characters (16 random bytes, new for each file)
//	then:   the file encrypted with `openssl enc -aes-256-cbc -K <key> -iv <IV>`
//	        (PKCS#7 padding, openssl's default), base64 encoded by `-a` (lines of 64 characters)
//
// Text keeps the file safe to handle with sed and head in the task, which has
// no other tools. There is no authentication tag: the integrity of a sealed
// file comes from the ETag pinning of every workspace read.
const (
	ivHexLength = 2 * aes.BlockSize
	// MaxFileBytes bounds one decrypted file.
	MaxFileBytes = 64 << 20
	// maxSealedBytes bounds one sealed file: the base64 of MaxFileBytes plus
	// padding, line breaks and the IV line.
	maxSealedBytes = MaxFileBytes/3*4 + MaxFileBytes/48 + 4096
	indexName      = "index"
	planJSONName   = "tfplan.json.enc"
)

// PlanKey is the random key one leg encrypts its plan files with. It is never
// logged and never stored in the clear: the leg's checkpoint holds it wrapped.
type PlanKey [32]byte

// NewPlanKey returns a random key.
func NewPlanKey() (PlanKey, error) {
	var k PlanKey
	if _, err := io.ReadFull(rand.Reader, k[:]); err != nil {
		return PlanKey{}, fmt.Errorf("terragrunt: could not make a plan key: %w", err)
	}
	return k, nil
}

// Hex is the key as KeyVar carries it.
func (k PlanKey) Hex() string { return hex.EncodeToString(k[:]) }

// WrapKey encrypts the key with the runner's cipher for KeyPurpose.
func WrapKey(ctx context.Context, c secrets.Cipher, k PlanKey) ([]byte, error) {
	wrapped, err := c.Encrypt(ctx, KeyPurpose, k[:])
	if err != nil {
		return nil, fmt.Errorf("terragrunt: could not wrap the plan key: %w", err)
	}
	return wrapped, nil
}

// UnwrapKey reverses WrapKey.
func UnwrapKey(ctx context.Context, c secrets.Cipher, wrapped []byte) (PlanKey, error) {
	plain, err := c.Decrypt(ctx, KeyPurpose, wrapped)
	if err != nil {
		return PlanKey{}, fmt.Errorf("terragrunt: could not unwrap the plan key: %w", err)
	}
	defer clear(plain)
	var k PlanKey
	if len(plain) != len(k) {
		return PlanKey{}, errors.New("terragrunt: the unwrapped plan key has the wrong length")
	}
	copy(k[:], plain)
	return k, nil
}

var errBadSealed = errors.New("terragrunt: the sealed file is damaged or was sealed with another key")

// Open decrypts one file as the task scripts encrypt it. Its errors never
// quote the content.
func Open(k PlanKey, sealed []byte) ([]byte, error) {
	if len(sealed) > maxSealedBytes {
		return nil, errBadSealed
	}
	line, body, found := bytes.Cut(sealed, []byte("\n"))
	if !found || len(line) != ivHexLength {
		return nil, errBadSealed
	}
	iv, err := hex.DecodeString(string(line))
	if err != nil {
		return nil, errBadSealed
	}
	ciphertext, err := base64.StdEncoding.DecodeString(string(bytes.Map(dropSpace, body)))
	if err != nil || len(ciphertext) == 0 || len(ciphertext)%aes.BlockSize != 0 {
		return nil, errBadSealed
	}
	block, err := aes.NewCipher(k[:])
	if err != nil {
		return nil, errBadSealed
	}
	plain := make([]byte, len(ciphertext))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(plain, ciphertext)
	pad := int(plain[len(plain)-1])
	if pad == 0 || pad > aes.BlockSize || pad > len(plain) {
		return nil, errBadSealed
	}
	for _, b := range plain[len(plain)-pad:] {
		if int(b) != pad {
			return nil, errBadSealed
		}
	}
	return plain[:len(plain)-pad], nil
}

func dropSpace(r rune) rune {
	if r == '\n' || r == '\r' || r == ' ' || r == '\t' {
		return -1
	}
	return r
}

// UnitPlan is one unit's decrypted `show -json`.
type UnitPlan struct {
	Unit     string
	ShowJSON []byte
}

// ReadPlans reads the Plans folder the plan task kept, pinned to what the task
// confirmed, and returns each unit's decrypted `show -json`, sorted by unit.
// The plan files themselves are not read.
//
// The folder holds `index` (one unit per line, relative to From; "." is From
// itself) and, for a unit U, `U/tfplan.enc` and `U/tfplan.json.enc` (for "."
// they sit at the top). A unit that is not in the index, or whose name has a
// ".." segment or a leading "/", is refused.
func ReadPlans(ctx context.Context, ws *workspace.Workspace, kept runcode.KeptOutput, k PlanKey) ([]UnitPlan, error) {
	if kept.Kind != string(workspace.Folder) {
		return nil, fmt.Errorf("terragrunt: %s is not a folder", kept.Path)
	}
	var index []byte
	sealedJSON := map[string][]byte{}
	err := ws.ReadFolderAt(ctx, kept.Path, workspace.At{ETag: kept.ETag, VersionID: kept.VersionID},
		func(name string, size int64, r io.Reader) error {
			switch {
			case name == indexName:
				data, err := readBounded(r, 1<<20)
				index = data
				return err
			case name == planJSONName || strings.HasSuffix(name, "/"+planJSONName):
				unit := "."
				if name != planJSONName {
					unit = strings.TrimSuffix(name, "/"+planJSONName)
				}
				data, err := readBounded(r, maxSealedBytes)
				sealedJSON[unit] = data
				return err
			}
			return nil
		})
	if err != nil {
		return nil, err
	}
	if index == nil {
		return nil, errors.New("terragrunt: the plans folder has no index")
	}
	listed := map[string]bool{}
	sc := bufio.NewScanner(bytes.NewReader(index))
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		unit := strings.TrimSuffix(sc.Text(), "\r")
		if unit == "" {
			continue
		}
		if err := checkUnitName(unit); err != nil {
			return nil, err
		}
		if listed[unit] {
			return nil, fmt.Errorf("terragrunt: the unit %q is listed twice", unit)
		}
		listed[unit] = true
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("terragrunt: the plans index is unreadable: %w", err)
	}
	for unit := range sealedJSON {
		if !listed[unit] {
			return nil, fmt.Errorf("terragrunt: the plans folder holds the unit %q, which the index does not list", unit)
		}
	}
	plans := make([]UnitPlan, 0, len(listed))
	for unit := range listed {
		sealed, ok := sealedJSON[unit]
		if !ok {
			return nil, fmt.Errorf("terragrunt: the unit %q has no plan in the plans folder", unit)
		}
		plain, err := Open(k, sealed)
		if err != nil {
			return nil, fmt.Errorf("unit %q: %w", unit, err)
		}
		if len(plain) > MaxFileBytes {
			return nil, fmt.Errorf("terragrunt: the plan of unit %q is larger than %d MiB", unit, MaxFileBytes>>20)
		}
		plans = append(plans, UnitPlan{Unit: unit, ShowJSON: plain})
	}
	sort.Slice(plans, func(i, j int) bool { return plans[i].Unit < plans[j].Unit })
	return plans, nil
}

// checkUnitName refuses a unit name that could point outside the plans folder.
func checkUnitName(unit string) error {
	if unit == "." {
		return nil
	}
	if strings.HasPrefix(unit, "/") || strings.IndexFunc(unit, unicode.IsControl) >= 0 {
		return fmt.Errorf("terragrunt: %q is not a usable unit name", unit)
	}
	for _, segment := range strings.Split(unit, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return fmt.Errorf("terragrunt: %q is not a usable unit name", unit)
		}
	}
	return nil
}

func readBounded(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.New("terragrunt: a file in the plans folder is too large")
	}
	return data, nil
}

// ReadOutputs reads the Outputs file the apply task kept and returns the
// decrypted `output -json`.
func ReadOutputs(ctx context.Context, ws *workspace.Workspace, kept runcode.KeptOutput, k PlanKey) ([]byte, error) {
	if kept.Kind != string(workspace.File) {
		return nil, fmt.Errorf("terragrunt: %s is not a file", kept.Path)
	}
	body, err := ws.ReadFileAt(ctx, kept.Path, workspace.At{ETag: kept.ETag, VersionID: kept.VersionID})
	if err != nil {
		return nil, err
	}
	defer func() { _ = body.Close() }()
	sealed, err := readBounded(body, maxSealedBytes)
	if err != nil {
		return nil, err
	}
	plain, err := Open(k, sealed)
	if err != nil {
		return nil, err
	}
	if len(plain) > MaxFileBytes {
		return nil, fmt.Errorf("terragrunt: the outputs are larger than %d MiB", MaxFileBytes>>20)
	}
	return plain, nil
}
