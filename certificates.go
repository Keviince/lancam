package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func makeTLS(dir string, ips []net.IP) (tls.Certificate, []byte, string, error) {
	root, key, err := loadOrCreateRoot(filepath.Join(dir, "local-ca.pem"))
	if err != nil {
		return tls.Certificate{}, nil, "", err
	}
	now := time.Now()
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, nil, "", err
	}
	leaf := &x509.Certificate{
		SerialNumber: serialNumber(),
		Subject:      pkix.Name{CommonName: "LanCam Local"},
		NotBefore:    now.Add(-time.Hour), NotAfter: now.AddDate(0, 0, 90),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames: []string{"localhost"}, IPAddresses: ips,
	}
	der, err := x509.CreateCertificate(rand.Reader, leaf, root, &leafKey.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, nil, "", err
	}
	fingerprint := sha256.Sum256(root.Raw)
	return tls.Certificate{Certificate: [][]byte{der, root.Raw}, PrivateKey: leafKey},
		root.Raw, strings.ToUpper(hex.EncodeToString(fingerprint[:])), nil
}

func loadOrCreateRoot(path string) (*x509.Certificate, *ecdsa.PrivateKey, error) {
	data, err := os.ReadFile(path)
	if err == nil {
		certBlock, rest := pem.Decode(data)
		keyBlock, _ := pem.Decode(rest)
		if certBlock == nil || keyBlock == nil {
			return nil, nil, fmt.Errorf("invalid local CA: %s", path)
		}
		cert, err := x509.ParseCertificate(certBlock.Bytes)
		if err != nil {
			return nil, nil, err
		}
		key, err := x509.ParseECPrivateKey(keyBlock.Bytes)
		if err != nil {
			return nil, nil, err
		}
		public, ok := cert.PublicKey.(*ecdsa.PublicKey)
		if !ok || !key.PublicKey.Equal(public) || !cert.IsCA {
			return nil, nil, errors.New("local CA certificate and key do not match")
		}
		if time.Until(cert.NotAfter) > 90*24*time.Hour {
			return cert, key, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, nil, err
	}
	now := time.Now()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	root := &x509.Certificate{
		SerialNumber: serialNumber(), Subject: pkix.Name{CommonName: "LanCam Local CA"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.AddDate(5, 0, 0),
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		IsCA:     true, BasicConstraintsValid: true, MaxPathLenZero: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, root, root, &key.PublicKey, key)
	if err != nil {
		return nil, nil, err
	}
	encodedKey, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, nil, err
	}
	saved := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	saved = append(saved, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: encodedKey})...)
	temp, err := os.CreateTemp(filepath.Dir(path), "ca-*")
	if err != nil {
		return nil, nil, err
	}
	defer os.Remove(temp.Name())
	_, writeErr := temp.Write(saved)
	if err := errors.Join(writeErr, temp.Close()); err != nil {
		return nil, nil, err
	}
	if err := os.Rename(temp.Name(), path); err != nil {
		return nil, nil, err
	}
	cert, err := x509.ParseCertificate(der)
	return cert, key, err
}

func serialNumber() *big.Int {
	var bytes [16]byte
	rand.Read(bytes[:])
	bytes[0] |= 1
	return new(big.Int).SetBytes(bytes[:])
}
