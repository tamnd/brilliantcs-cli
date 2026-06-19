package brilliantcs

import (
	"testing"
)

func TestDomainScheme(t *testing.T) {
	info := Domain{}.Info()
	if info.Scheme != "brilliantcs" {
		t.Errorf("Scheme = %q, want brilliantcs", info.Scheme)
	}
}
