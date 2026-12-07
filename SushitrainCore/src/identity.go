// Copyright (C) 2026 Tommy van der Vorst
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.
package sushitrain

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rsa"
	"crypto/x509"
	"errors"
)

type IdentityKeyInfo struct {
	CommonName string
	KeyType    string
	// KeySizeBits is the public key size, not the equivalent security strength.
	KeySizeBits int
}

// IdentityKeyInfo describes the certificate and public key of the active local identity.
func (clt *Client) IdentityKeyInfo() (*IdentityKeyInfo, error) {
	if clt.cert == nil || len(clt.cert.Certificate) == 0 {
		return nil, errors.New("local identity certificate is unavailable")
	}
	cert, err := x509.ParseCertificate(clt.cert.Certificate[0])
	if err != nil {
		return nil, err
	}
	info := &IdentityKeyInfo{
		CommonName: cert.Subject.CommonName,
		KeyType:    cert.PublicKeyAlgorithm.String(),
	}
	switch key := cert.PublicKey.(type) {
	case *rsa.PublicKey:
		info.KeySizeBits = key.N.BitLen()
	case *ecdsa.PublicKey:
		info.KeySizeBits = key.Curve.Params().BitSize
	case ed25519.PublicKey:
		info.KeySizeBits = len(key) * 8
	}
	return info, nil
}
