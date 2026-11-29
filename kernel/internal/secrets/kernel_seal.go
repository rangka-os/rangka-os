package secrets

import (
	"context"
	"fmt"
)

// KernelScope is the rk_org_keys scope of the installation's own data key: values that belong to the kernel and not
// to one organisation, such as the TOTP secrets of two-factor sign-in (contract 0100 §3). An organisation id never
// starts with "_", so it cannot collide; an organisation archive never holds it (its filter is org_id = <org>).
const KernelScope = "_kernel"

// SealKernel seals plain under the kernel data key (made on first use, wrapped by the KEK), bound to aad. It returns
// the ciphertext, the nonce and the data key's id; ErrKeyMissing without a KEK.
func (s *Service) SealKernel(ctx context.Context, aad string, plain []byte) (ct, nonce []byte, keyID string, err error) {
	if s == nil || s.KEK == nil {
		return nil, nil, "", ErrKeyMissing
	}
	keyID, dek, err := s.orgKey(ctx, s.DB, KernelScope)
	if err != nil {
		return nil, nil, "", err
	}
	ct, nonce, err = seal(dek, plain, []byte(aad))
	return ct, nonce, keyID, err
}

// OpenKernel opens what SealKernel sealed with the data key keyID; ErrKeyMissing without a KEK, ErrDecrypt when the
// value, the key or aad do not match.
func (s *Service) OpenKernel(ctx context.Context, keyID string, ct, nonce []byte, aad string) ([]byte, error) {
	if s == nil || s.KEK == nil {
		return nil, ErrKeyMissing
	}
	res, err := s.DB.Query(ctx, "select wrapped, nonce, kek_id from rk_org_keys where org_id = $1 and dek_id = $2", KernelScope, keyID)
	if err != nil {
		return nil, err
	}
	if len(res.Rows) == 0 {
		return nil, fmt.Errorf("%w: kernel data key %s is missing", ErrDecrypt, keyID)
	}
	r := res.Rows[0]
	dek, err := s.KEK.unwrap(ctx, KernelScope, keyID, r[2].(string), r[0].([]byte), r[1].([]byte))
	if err != nil {
		return nil, err
	}
	return open(dek, ct, nonce, []byte(aad))
}

// CanSeal reports whether the kernel has a KEK to seal kernel values with.
func (s *Service) CanSeal() bool { return s != nil && s.KEK != nil }
