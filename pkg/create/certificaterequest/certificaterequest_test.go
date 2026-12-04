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

package certificaterequest

import (
	"crypto/mldsa"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"os"
	"testing"

	"github.com/cert-manager/cert-manager/pkg/client/clientset/versioned/fake"
	"github.com/cert-manager/cert-manager/pkg/util/pki"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/cli-runtime/pkg/genericclioptions"

	"github.com/cert-manager/cmctl/v2/pkg/factory"
)

func TestValidate(t *testing.T) {
	tests := map[string]struct {
		inputFile    string
		inputArgs    []string
		keyFilename  string
		certFilename string
		fetchCert    bool

		expErr    bool
		expErrMsg string
	}{
		"CR name not passed as arg throws error": {
			inputFile: "example.yaml",
			inputArgs: []string{},
			expErr:    true,
			expErrMsg: "the name of the CertificateRequest to be created has to be provided as argument",
		},
		"More than one arg throws error": {
			inputFile: "example.yaml",
			inputArgs: []string{"hello", "World"},
			expErr:    true,
			expErrMsg: "only one argument can be passed in: the name of the CertificateRequest",
		},
		"not specifying path to yaml manifest throws error": {
			inputFile: "",
			inputArgs: []string{"hello"},
			expErr:    true,
			expErrMsg: "the path to a YAML manifest of a Certificate resource cannot be empty, please specify by using --from-certificate-file flag",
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
			expErrMsg:    "cannot specify file to store certificate if not waiting for and fetching certificate, please set --fetch-certificate flag",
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

// Test Run tests the Run function's error behaviour up where it fails before interacting with
// other components, e.g. writing private key to file.
func TestRun(t *testing.T) {
	const (
		crName = "testcr-3"
		ns1    = "testns-1"
		ns2    = "testns-2"
	)

	tests := map[string]struct {
		inputFileContent string
		inputArgs        []string
		inputNamespace   string
		keyFilename      string
		certFilename     string
		fetchCert        bool

		expErr    bool
		expErrMsg string
	}{
		// Build clients
		"conflicting namespaces defined in flag and file": {
			inputFileContent: `---
apiVersion: cert-manager.io/v1
kind: Certificate
metadata:
  name: testcert-1
  namespace: testns-1
spec:
  isCA: true
  secretName: ca-key-pair
  commonName: my-csi-app
  issuerRef:
    name: selfsigned-issuer
    kind: Issuer
    group: cert-manager.io
`,
			inputArgs:      []string{crName},
			inputNamespace: ns2,
			keyFilename:    "",
			expErr:         true,
			expErrMsg:      "the namespace from the provided object \"testns-1\" does not match the namespace \"testns-2\". You must pass '--namespace=testns-1' to perform this operation.",
		},
		"file passed in defines resource other than certificate": {
			inputFileContent: `---
apiVersion: cert-manager.io/v1
kind: Issuer
metadata:
  name: ca-issuer
  namespace: testns-1
spec:
  ca:
    secretName: ca-key-pair
`,
			inputArgs:      []string{crName},
			inputNamespace: ns1,
			keyFilename:    "",
			expErr:         true,
			expErrMsg:      "decoded object is not a v1 Certificate",
		},
		"empty manifest file throws error": {
			inputFileContent: ``,
			inputArgs:        []string{crName},
			inputNamespace:   ns1,
			keyFilename:      "",
			expErr:           true,
			expErrMsg:        "no objects found in manifest file \"testfile.yaml\". Expected one Certificate object",
		},
		"manifest file with multiple objects throws error": {
			inputFileContent: `---
apiVersion: cert-manager.io/v1
kind: Issuer
metadata:
  name: ca-issuer
  namespace: testns-1
spec:
  ca:
    secretName: ca-key-pair
---
apiVersion: cert-manager.io/v1
kind: Certificate
metadata:
  name: testcert-1
  namespace: testns-1
spec:
  isCA: true
  secretName: ca-key-pair
  commonName: my-csi-app
  issuerRef:
    name: selfsigned-issuer
    kind: Issuer
    group: cert-manager.io`,
			inputArgs:      []string{crName},
			inputNamespace: ns1,
			keyFilename:    "",
			expErr:         true,
			expErrMsg:      "multiple objects found in manifest file \"testfile.yaml\". Expected only one Certificate object",
		},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile("testfile.yaml", []byte(test.inputFileContent), 0600); err != nil {
				t.Fatalf("error creating test file %#v", err)
			}
			defer os.Remove("testfile.yaml")

			// Options to run create CR command
			opts := &Options{
				InputFilename: "testfile.yaml",
				KeyFilename:   test.keyFilename,
				CertFileName:  test.certFilename,
				Factory: &factory.Factory{
					Namespace:        test.inputNamespace,
					EnforceNamespace: test.inputNamespace != "",
				},
			}

			// Validating args and flags
			err := opts.Validate(test.inputArgs)
			if err != nil {
				t.Fatal(err)
			}

			// Create CR
			err = opts.Run(t.Context(), test.inputArgs)
			if err != nil {
				if !test.expErr {
					t.Fatalf("got unexpected error when trying to create CR: %v", err)
				}
				if err.Error() != test.expErrMsg {
					t.Fatalf("got unexpected error when trying to create CR, expected: %v; actual: %v", test.expErrMsg, err)
				}
			} else if test.expErr {
				// got no error
				t.Errorf("expected but got no error when creating CR")
			}
		})
	}
}

// TestRunMLDSA runs the command end to end, with a fake clientset, for
// Certificates that ask for ML-DSA private keys.
func TestRunMLDSA(t *testing.T) {
	const (
		crName = "testcr-mldsa"
		ns     = "testns-1"
	)

	tests := map[string]struct {
		sizeLine      string
		expParameters mldsa.Parameters
	}{
		"size not set defaults to ML-DSA-44": {
			expParameters: mldsa.MLDSA44(),
		},
		"size 65 selects ML-DSA-65": {
			sizeLine:      "    size: 65\n",
			expParameters: mldsa.MLDSA65(),
		},
		"size 87 selects ML-DSA-87": {
			sizeLine:      "    size: 87\n",
			expParameters: mldsa.MLDSA87(),
		},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			t.Chdir(t.TempDir())

			manifest := fmt.Sprintf(`apiVersion: cert-manager.io/v1
kind: Certificate
metadata:
  name: testcert-mldsa
  namespace: %s
spec:
  commonName: example.com
  dnsNames:
  - example.com
  secretName: example-com-tls
  privateKey:
    algorithm: MLDSA
%s  issuerRef:
    name: ca-issuer
    kind: Issuer
    group: cert-manager.io
`, ns, test.sizeLine)
			if err := os.WriteFile("testfile.yaml", []byte(manifest), 0600); err != nil {
				t.Fatal(err)
			}

			cmClient := fake.NewClientset()
			streams, _, _, _ := genericclioptions.NewTestIOStreams()
			opts := &Options{
				InputFilename: "testfile.yaml",
				IOStreams:     streams,
				Factory: &factory.Factory{
					Namespace: ns,
					CMClient:  cmClient,
				},
			}

			if err := opts.Validate([]string{crName}); err != nil {
				t.Fatal(err)
			}
			if err := opts.Run(t.Context(), []string{crName}); err != nil {
				t.Fatalf("unexpected error creating the CertificateRequest: %v", err)
			}

			// The private key is written to <name>.key as a PKCS#8 ML-DSA key.
			keyPEM, err := os.ReadFile(crName + ".key")
			if err != nil {
				t.Fatal(err)
			}
			if block, _ := pem.Decode(keyPEM); block == nil || block.Type != "PRIVATE KEY" {
				t.Errorf("expected a PKCS#8 \"PRIVATE KEY\" PEM block, got %q", keyPEM)
			}
			signer, err := pki.DecodePrivateKeyBytes(keyPEM)
			if err != nil {
				t.Fatal(err)
			}
			key, ok := signer.(*mldsa.PrivateKey)
			if !ok {
				t.Fatalf("expected an ML-DSA private key, got %T", signer)
			}
			if key.PublicKey().Parameters() != test.expParameters {
				t.Errorf("unexpected key parameters, exp=%v got=%v", test.expParameters, key.PublicKey().Parameters())
			}

			cr, err := cmClient.CertmanagerV1().CertificateRequests(ns).Get(t.Context(), crName, metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}

			// The usages are left unset for the issuer to default, as for
			// other key algorithms.
			if len(cr.Spec.Usages) != 0 {
				t.Errorf("expected no usages on the CertificateRequest, got %v", cr.Spec.Usages)
			}

			block, _ := pem.Decode(cr.Spec.Request)
			if block == nil {
				t.Fatal("failed to decode the CSR PEM")
			}
			csr, err := x509.ParseCertificateRequest(block.Bytes)
			if err != nil {
				t.Fatal(err)
			}
			if err := csr.CheckSignature(); err != nil {
				t.Errorf("invalid CSR signature: %v", err)
			}
			pub, ok := csr.PublicKey.(*mldsa.PublicKey)
			if !ok {
				t.Fatalf("expected an ML-DSA public key in the CSR, got %T", csr.PublicKey)
			}
			if !pub.Equal(key.PublicKey()) {
				t.Error("the CSR public key does not match the private key written to file")
			}

			// The CSR encodes digital signature alone, because RFC 9881
			// forbids key encipherment for ML-DSA keys.
			template, err := pki.CertificateTemplateFromCSR(csr)
			if err != nil {
				t.Fatal(err)
			}
			if template.KeyUsage != x509.KeyUsageDigitalSignature {
				t.Errorf("unexpected key usage encoded in the CSR, exp=%v got=%v", x509.KeyUsageDigitalSignature, template.KeyUsage)
			}
		})
	}
}
