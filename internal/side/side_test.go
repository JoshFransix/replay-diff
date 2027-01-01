package side

import (
	"archive/tar"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/JoshFransix/replay-diff/internal/gateway"
)

func TestEnvironmentKeepsExistingLists(t *testing.T) {
	java := " -Djavax.net.ssl.trustStore=/replay-diff/trust.jks -Djavax.net.ssl.trustStoreType=JKS -Djavax.net.ssl.trustStorePassword=changeit"
	got := environment(
		[]string{"PATH=/bin", "JAVA_TOOL_OPTIONS=-Xmx1g", "PHP_INI_SCAN_DIR=/image"},
		map[string]string{"APP_ENV": "testing", "JAVA_TOOL_OPTIONS": "-Xmx2g", "SSL_CERT_FILE": "/mine"},
	)
	for _, want := range []string{"APP_ENV=testing", "JAVA_TOOL_OPTIONS=-Xmx2g" + java, "PHP_INI_SCAN_DIR=/image:/replay-diff/php", "SSL_CERT_FILE=/replay-diff/ca.pem"} {
		if !slices.Contains(got, want) {
			t.Errorf("%q is missing from %q", want, got)
		}
	}
	if slices.Contains(got, "PATH=/bin") {
		t.Error("the image environment was copied")
	}
	if got := environment(nil, nil); !slices.Contains(got, "PHP_INI_SCAN_DIR=:/replay-diff/php") {
		t.Errorf("PHP default folder is lost: %q", got)
	}
}

func TestExplain(t *testing.T) {
	ok, bad := gateway.Query{SQL: "a"}, gateway.Query{SQL: "b", Error: "42P07 relation exists"}
	if got := explain([]gateway.Query{bad, ok}, "stack"); got != "the last failed query got 42P07 relation exists\nstack" {
		t.Errorf("got %q", got)
	}
	if got := explain([]gateway.Query{ok}, "stack"); got != "stack" {
		t.Errorf("got %q", got)
	}
}

func TestArchiveHoldsTheTrustFiles(t *testing.T) {
	ca, err := gateway.NewCA()
	if err != nil {
		t.Fatal(err)
	}
	files, err := trustFiles(ca)
	if err != nil {
		t.Fatal(err)
	}
	r, err := archive(files)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for tr := tar.NewReader(r); ; {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, h.Name)
	}
	if got := strings.Join(names, " "); got != "replay-diff/ca.pem replay-diff/php/replay-diff.ini replay-diff/trust.jks" {
		t.Errorf("names = %q", got)
	}
}
