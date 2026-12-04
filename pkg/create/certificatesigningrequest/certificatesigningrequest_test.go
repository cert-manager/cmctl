/*
Copyright 2020 The cert-manager Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package certificatesigningrequest

import (
	"crypto/mldsa"
	"crypto/x509"
	"encoding/pem"
	"slices"
	"testing"

	cmapi "github.com/cert-manager/cert-manager/pkg/apis/certmanager/v1"
	"github.com/cert-manager/cert-manager/pkg/util/pki"
	certificatesv1 "k8s.io/api/certificates/v1"
)

func Test_Validate(t *testing.T) {
	tests := map[string]struct {
		inputFile    string
		inputArgs    []string
		keyFilename  string
		certFilename string
		fetchCert    bool

		expErr    bool
		expErrMsg string
	}{
		"CSR name not passed as arg throws error": {
			inputFile: "example.yaml",
			inputArgs: []string{},
			expErr:    true,
			expErrMsg: "the name of the CertificateSigningRequest to be created has to be provided as argument",
		},
		"More than one arg throws error": {
			inputFile: "example.yaml",
			inputArgs: []string{"hello", "World"},
			expErr:    true,
			expErrMsg: "only one argument can be passed in: the name of the CertificateSigningRequest",
		},
		"not specifying path to yaml manifest throws error": {
			inputFile: "",
			inputArgs: []string{"hello"},
			expErr:    true,
			expErrMsg: "the path to a YAML manifest of a Certificate resource cannot be empty, please specify by using --from-certificate-file or -f flag",
		},
		"key filename and cert filename are optional flags": {
			inputFile:    "example.yaml",
			inputArgs:    []string{"hello"},
			keyFilename:  "",
			certFilename: "",
			expErr:       false,
		},
		"identical key filename and cert filename throws error": {
			inputFile:    "example.yaml",
			inputArgs:    []string{"hello"},
			keyFilename:  "same",
			certFilename: "same",
			expErr:       true,
			expErrMsg:    "the file to store private key cannot be the same as the file to store certificate",
		},
		"cannot specify cert filename without fetch-certificate flag": {
			inputFile:    "example.yaml",
			inputArgs:    []string{"hello"},
			certFilename: "cert.crt",
			fetchCert:    false,
			expErr:       true,
			expErrMsg:    "cannot specify file to store certificate if not waiting for and fetching certificate, please set --fetch-certificate or -w flag",
		},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			opts := &Options{
				InputFilename: test.inputFile,
				KeyFilename:   test.keyFilename,
				CertFileName:  test.certFilename,
				FetchCert:     test.fetchCert,
			}

			// Validating args and flags
			err := opts.Validate(test.inputArgs)
			if err != nil {
				if !test.expErr {
					t.Fatalf("got unexpected error when validating args and flags: %v", err)
				}
				if err.Error() != test.expErrMsg {
					t.Fatalf("got unexpected error when validating args and flags, expected: %v; actual: %v", test.expErrMsg, err)
				}
			} else if test.expErr {
				// got no error
				t.Errorf("expected but got no error validating args and flags")
			}
		})
	}
}

func Test_buildCertificateSigningRequest(t *testing.T) {
	tests := map[string]struct {
		privateKey *cmapi.CertificatePrivateKey
		usages     []cmapi.KeyUsage
		isCA       bool

		expPublicKeyAlgorithm x509.PublicKeyAlgorithm
		expMLDSAParameters    mldsa.Parameters
		expUsages             []certificatesv1.KeyUsage
	}{
		"ECDSA key without usages gets the default usages": {
			privateKey:            &cmapi.CertificatePrivateKey{Algorithm: cmapi.ECDSAKeyAlgorithm},
			expPublicKeyAlgorithm: x509.ECDSA,
			expUsages:             []certificatesv1.KeyUsage{certificatesv1.UsageDigitalSignature, certificatesv1.UsageKeyEncipherment},
		},
		"ML-DSA key without size or usages gets ML-DSA-44 and digital signature alone": {
			privateKey:            &cmapi.CertificatePrivateKey{Algorithm: cmapi.MLDSAKeyAlgorithm},
			expPublicKeyAlgorithm: x509.MLDSA,
			expMLDSAParameters:    mldsa.MLDSA44(),
			expUsages:             []certificatesv1.KeyUsage{certificatesv1.UsageDigitalSignature},
		},
		"ML-DSA-87 key without usages gets digital signature alone": {
			privateKey:            &cmapi.CertificatePrivateKey{Algorithm: cmapi.MLDSAKeyAlgorithm, Size: 87},
			expPublicKeyAlgorithm: x509.MLDSA,
			expMLDSAParameters:    mldsa.MLDSA87(),
			expUsages:             []certificatesv1.KeyUsage{certificatesv1.UsageDigitalSignature},
		},
		"ML-DSA CA key without usages gets cert sign and digital signature": {
			privateKey:            &cmapi.CertificatePrivateKey{Algorithm: cmapi.MLDSAKeyAlgorithm, Size: 65},
			isCA:                  true,
			expPublicKeyAlgorithm: x509.MLDSA,
			expMLDSAParameters:    mldsa.MLDSA65(),
			expUsages:             []certificatesv1.KeyUsage{certificatesv1.UsageDigitalSignature, certificatesv1.UsageCertSign},
		},
		"ML-DSA key with explicit usages keeps them": {
			privateKey:            &cmapi.CertificatePrivateKey{Algorithm: cmapi.MLDSAKeyAlgorithm},
			usages:                []cmapi.KeyUsage{cmapi.UsageDigitalSignature, cmapi.UsageServerAuth},
			expPublicKeyAlgorithm: x509.MLDSA,
			expMLDSAParameters:    mldsa.MLDSA44(),
			expUsages:             []certificatesv1.KeyUsage{certificatesv1.UsageDigitalSignature, certificatesv1.UsageServerAuth},
		},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			crt := &cmapi.Certificate{
				Spec: cmapi.CertificateSpec{
					CommonName: "example.com",
					DNSNames:   []string{"example.com"},
					PrivateKey: test.privateKey,
					Usages:     test.usages,
					IsCA:       test.isCA,
				},
			}

			signer, err := pki.GeneratePrivateKeyForCertificate(crt)
			if err != nil {
				t.Fatal(err)
			}
			keyPEM, err := pki.EncodePrivateKey(signer, crt.Spec.PrivateKey.Encoding)
			if err != nil {
				t.Fatal(err)
			}

			csr, err := buildCertificateSigningRequest(crt, keyPEM, "test-csr", "issuers.cert-manager.io/default.test-issuer")
			if err != nil {
				t.Fatal(err)
			}

			if !slices.Equal(csr.Spec.Usages, test.expUsages) {
				t.Errorf("unexpected usages, exp=%v got=%v", test.expUsages, csr.Spec.Usages)
			}

			block, _ := pem.Decode(csr.Spec.Request)
			if block == nil {
				t.Fatal("failed to decode the CSR PEM")
			}
			req, err := x509.ParseCertificateRequest(block.Bytes)
			if err != nil {
				t.Fatal(err)
			}
			if err := req.CheckSignature(); err != nil {
				t.Errorf("invalid CSR signature: %v", err)
			}
			if req.PublicKeyAlgorithm != test.expPublicKeyAlgorithm {
				t.Errorf("unexpected public key algorithm, exp=%v got=%v", test.expPublicKeyAlgorithm, req.PublicKeyAlgorithm)
			}
			if test.expPublicKeyAlgorithm == x509.MLDSA {
				pub, ok := req.PublicKey.(*mldsa.PublicKey)
				if !ok {
					t.Fatalf("expected an ML-DSA public key, got %T", req.PublicKey)
				}
				if pub.Parameters() != test.expMLDSAParameters {
					t.Errorf("unexpected ML-DSA parameters, exp=%v got=%v", test.expMLDSAParameters, pub.Parameters())
				}
			}
		})
	}
}
