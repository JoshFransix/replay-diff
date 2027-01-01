package side

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/JoshFransix/replay-diff/internal/gateway"
)

const (
	caFile     = "/replay-diff/ca.pem"
	storeFile  = "/replay-diff/trust.jks"
	phpFolder  = "/replay-diff/php"
	phpIniFile = phpFolder + "/replay-diff.ini"
)

func trustFiles(ca gateway.CA) (map[string][]byte, error) {
	store, err := ca.TrustStore()
	if err != nil {
		return nil, err
	}
	return map[string][]byte{
		caFile:     ca.CertPEM,
		storeFile:  store,
		phpIniFile: fmt.Appendf(nil, "curl.cainfo=%s\nopenssl.cafile=%s\n", caFile, caFile),
	}, nil
}

// environment adds what each language needs to trust the run CA. Two of the variables
// hold lists, so what the image or the config already put there is kept.
func environment(image []string, app map[string]string) []string {
	env := maps.Clone(app)
	if env == nil {
		env = map[string]string{}
	}
	current := func(name string) string {
		if v, ok := app[name]; ok {
			return v
		}
		for _, pair := range image {
			if v, ok := strings.CutPrefix(pair, name+"="); ok {
				return v
			}
		}
		return ""
	}
	for _, name := range []string{"SSL_CERT_FILE", "NODE_EXTRA_CA_CERTS", "REQUESTS_CA_BUNDLE", "CURL_CA_BUNDLE"} {
		env[name] = caFile
	}
	// An empty part before the colon stands for the folder PHP was built with.
	env["PHP_INI_SCAN_DIR"] = current("PHP_INI_SCAN_DIR") + ":" + phpFolder
	env["JAVA_TOOL_OPTIONS"] = strings.TrimSpace(fmt.Sprintf("%s -Djavax.net.ssl.trustStore=%s -Djavax.net.ssl.trustStoreType=JKS -Djavax.net.ssl.trustStorePassword=%s",
		current("JAVA_TOOL_OPTIONS"), storeFile, gateway.TrustStorePassword))

	out := make([]string, 0, len(env))
	for _, name := range slices.Sorted(maps.Keys(env)) {
		out = append(out, name+"="+env[name])
	}
	return out
}
