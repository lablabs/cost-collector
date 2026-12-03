package pricing

import (
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

func TestPublicationID(t *testing.T) {
	got, err := PublicationID("/offers/v1.0/aws/AmazonEC2/20261201195509/eu-west-1/index.json")
	if err != nil || got != "20261201195509" {
		t.Fatalf("got %q, %v", got, err)
	}
	if _, err := PublicationID("/bad"); err == nil {
		t.Fatal("want error for /bad")
	}
}

func TestParseOfferFilters(t *testing.T) {
	f, err := os.Open("testdata/offer_eu-west-1.json")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	fetched := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	rows, err := ParseOffer(f, "eu-west-1", "20261201195509", []string{"Linux"}, fetched)
	if err != nil {
		t.Fatal(err)
	}
	want := OnDemandPrice{
		Region: "eu-west-1", InstanceType: "m5.large", OperatingSystem: "Linux", Tenancy: "Shared",
		PublicationID: "20261201195509", SKU: "SKUMATCH",
		EffectiveFrom: time.Date(2026, 12, 1, 19, 55, 9, 0, time.UTC),
		PricePerHour:  "0.1070000000", FetchedAt: fetched,
	}
	if len(rows) != 1 || rows[0] != want {
		t.Fatalf("got %+v", rows)
	}
}

type countReader struct {
	r io.Reader
	n int64
}

func (c *countReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

func TestParseOfferStreamsProducts(t *testing.T) {
	f, err := os.Open("testdata/offer_eu-west-1.json")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	st, _ := f.Stat()
	cr := &countReader{r: f} // hides Seek
	if _, err := ParseOffer(cr, "eu-west-1", "p", []string{"Linux"}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if cr.n != st.Size() {
		t.Fatalf("read %d bytes, file is %d", cr.n, st.Size())
	}
}

func TestParseOfferTermsFirstFails(t *testing.T) {
	f, err := os.Open("testdata/offer_terms_first.json")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := ParseOffer(f, "eu-west-1", "p", []string{"Linux"}, time.Time{}); err == nil {
		t.Fatal("want error when terms precede products")
	}
}

func TestParseOfferMissingPublicationDateFails(t *testing.T) {
	for name, doc := range map[string]string{
		"absent":      `{"products":{},"terms":{"OnDemand":{}}}`,
		"after terms": `{"products":{},"terms":{"OnDemand":{}},"publicationDate":"2026-12-01T19:55:09Z"}`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ParseOffer(strings.NewReader(doc), "eu-west-1", "p", []string{"Linux"}, time.Time{})
			if err == nil || !strings.Contains(err.Error(), "publicationDate") {
				t.Fatalf("got %v", err)
			}
		})
	}
}
