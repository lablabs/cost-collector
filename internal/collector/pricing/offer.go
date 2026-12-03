package pricing

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"
)

var publicationRe = regexp.MustCompile(`/AmazonEC2/([^/]+)/`)

// PublicationID returns the version token from a currentVersionUrl.
func PublicationID(currentVersionURL string) (string, error) {
	m := publicationRe.FindStringSubmatch(currentVersionURL)
	if m == nil {
		return "", fmt.Errorf("no publication ID in %q", currentVersionURL)
	}
	return m[1], nil
}

type offerProduct struct {
	ProductFamily string            `json:"productFamily"`
	Attributes    map[string]string `json:"attributes"`
}

type offerTerm struct {
	PriceDimensions map[string]struct {
		Unit         string            `json:"unit"`
		PricePerUnit map[string]string `json:"pricePerUnit"`
	} `json:"priceDimensions"`
}

// ParseOffer reads an EC2 offer file as a stream and returns the matching prices.
func ParseOffer(r io.Reader, region, publicationID string, operatingSystems []string, fetchedAt time.Time) ([]OnDemandPrice, error) {
	dec := json.NewDecoder(r)
	if err := expectDelim(dec, '{'); err != nil {
		return nil, err
	}
	var (
		effective   time.Time
		kept        = map[string]offerProduct{}
		sawProducts bool
		rows        []OnDemandPrice
	)
	for dec.More() {
		key, err := readKey(dec)
		if err != nil {
			return nil, err
		}
		switch key {
		case "publicationDate":
			var s string
			if err := dec.Decode(&s); err != nil {
				return nil, fmt.Errorf("read publicationDate: %w", err)
			}
			if effective, err = time.Parse(time.RFC3339, s); err != nil {
				return nil, fmt.Errorf("parse publicationDate: %w", err)
			}
		case "products":
			sawProducts = true
			err = eachEntry(dec, func(sku string) error {
				var p offerProduct
				if err := dec.Decode(&p); err != nil {
					return err
				}
				if matchesProduct(p, operatingSystems) {
					kept[sku] = p
				}
				return nil
			})
			if err != nil {
				return nil, fmt.Errorf("read products: %w", err)
			}
		case "terms":
			if !sawProducts {
				return nil, errors.New("offer file has terms before products")
			}
			if effective.IsZero() {
				return nil, errors.New("offer file has no publicationDate before terms")
			}
			rows, err = parseTerms(dec, kept, region, publicationID, effective, fetchedAt)
			if err != nil {
				return nil, fmt.Errorf("read terms: %w", err)
			}
		default:
			if err := skipValue(dec); err != nil {
				return nil, fmt.Errorf("skip %s: %w", key, err)
			}
		}
	}
	if err := expectDelim(dec, '}'); err != nil {
		return nil, err
	}
	if effective.IsZero() {
		return nil, errors.New("offer file has no publicationDate")
	}
	// Drain trailing bytes (whitespace) so the input is consumed exactly once.
	if _, err := io.Copy(io.Discard, io.MultiReader(dec.Buffered(), r)); err != nil {
		return nil, err
	}
	return rows, nil
}

func matchesProduct(p offerProduct, operatingSystems []string) bool {
	a := p.Attributes
	return p.ProductFamily == "Compute Instance" &&
		a["locationType"] == "AWS Region" &&
		strings.Contains(a["usagetype"], "BoxUsage") &&
		a["capacitystatus"] == "Used" &&
		a["tenancy"] == "Shared" &&
		a["preInstalledSw"] == "NA" &&
		a["licenseModel"] == "No License required" &&
		a["marketoption"] == "OnDemand" &&
		slices.Contains(operatingSystems, a["operatingSystem"])
}

func parseTerms(dec *json.Decoder, kept map[string]offerProduct, region, publicationID string, effective, fetchedAt time.Time) ([]OnDemandPrice, error) {
	var rows []OnDemandPrice
	if err := expectDelim(dec, '{'); err != nil {
		return nil, err
	}
	for dec.More() {
		kind, err := readKey(dec)
		if err != nil {
			return nil, err
		}
		if kind != "OnDemand" {
			if err := skipValue(dec); err != nil {
				return nil, err
			}
			continue
		}
		err = eachEntry(dec, func(sku string) error {
			p, ok := kept[sku]
			if !ok {
				return skipValue(dec)
			}
			var offerTerms map[string]offerTerm
			if err := dec.Decode(&offerTerms); err != nil {
				return err
			}
			price, err := hourlyUSD(sku, offerTerms)
			if err != nil {
				return err
			}
			rows = append(rows, OnDemandPrice{
				Region: region, InstanceType: p.Attributes["instanceType"], OperatingSystem: p.Attributes["operatingSystem"],
				Tenancy: p.Attributes["tenancy"], PublicationID: publicationID, SKU: sku,
				EffectiveFrom: effective, PricePerHour: price, FetchedAt: fetchedAt,
			})
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return rows, expectDelim(dec, '}')
}

func hourlyUSD(sku string, terms map[string]offerTerm) (string, error) {
	found := ""
	for _, t := range terms {
		for _, d := range t.PriceDimensions {
			if d.Unit != "Hrs" {
				continue
			}
			if found != "" {
				return "", fmt.Errorf("sku %s has more than one hourly price", sku)
			}
			found = d.PricePerUnit["USD"]
		}
	}
	if found == "" {
		return "", fmt.Errorf("sku %s has no hourly USD price", sku)
	}
	return found, nil
}

// eachEntry walks one JSON object and calls fn at each value, which fn must consume.
func eachEntry(dec *json.Decoder, fn func(key string) error) error {
	if err := expectDelim(dec, '{'); err != nil {
		return err
	}
	for dec.More() {
		key, err := readKey(dec)
		if err != nil {
			return err
		}
		if err := fn(key); err != nil {
			return err
		}
	}
	return expectDelim(dec, '}')
}

func readKey(dec *json.Decoder) (string, error) {
	tok, err := dec.Token()
	if err != nil {
		return "", err
	}
	key, ok := tok.(string)
	if !ok {
		return "", fmt.Errorf("expected object key, got %v", tok)
	}
	return key, nil
}

func expectDelim(dec *json.Decoder, want json.Delim) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if d, ok := tok.(json.Delim); !ok || d != want {
		return fmt.Errorf("expected %q, got %v", want, tok)
	}
	return nil
}

// skipValue consumes one JSON value token by token without buffering it.
func skipValue(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	d, ok := tok.(json.Delim)
	if !ok || (d != '{' && d != '[') {
		return nil
	}
	for depth := 1; depth > 0; {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		if d, ok := tok.(json.Delim); ok {
			switch d {
			case '{', '[':
				depth++
			default:
				depth--
			}
		}
	}
	return nil
}
