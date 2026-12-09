package sso

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/beevik/etree"
	"github.com/crewjam/saml"
)

// MetadataInfo is what the owner's form takes from a provider's metadata (contract 0096 §1.1).
type MetadataInfo struct {
	EntityID string   `json:"idp_entity_id"`
	SSOURL   string   `json:"idp_sso_url"`
	Certs    []string `json:"idp_certs"`
}

// MaxMetadata bounds a metadata document.
const MaxMetadata = 1 << 20

// ErrMetadata is metadata the kernel cannot use; the message is the copy to show.
type ErrMetadata struct{ Message string }

func (e *ErrMetadata) Error() string { return e.Message }

const mdNS = "urn:oasis:names:tc:SAML:2.0:metadata"

// ParseMetadata reads one provider EntityDescriptor: its entityID, the HTTP-Redirect SingleSignOnService and the
// signing certificates (KeyDescriptors with use signing or no use). A DTD, an EntitiesDescriptor with more than
// one entity and a document without an IDPSSODescriptor are refused.
func ParseMetadata(data []byte) (*MetadataInfo, error) {
	if len(data) > MaxMetadata {
		return nil, &ErrMetadata{"Metadata terlalu besar (maksimal 1 MiB)."}
	}
	if bytes.Contains(data, []byte("<!DOCTYPE")) || bytes.Contains(data, []byte("<!ENTITY")) {
		return nil, &ErrMetadata{"Metadata tidak boleh memuat DTD."}
	}
	doc := etree.NewDocument()
	if err := doc.ReadFromBytes(data); err != nil || doc.Root() == nil {
		return nil, &ErrMetadata{"Metadata bukan XML yang valid."}
	}
	root := doc.Root()
	if root.NamespaceURI() != mdNS {
		return nil, &ErrMetadata{"Ini bukan metadata SAML."}
	}
	switch root.Tag {
	case "EntityDescriptor":
	case "EntitiesDescriptor":
		var ents []*etree.Element
		for _, c := range root.ChildElements() {
			if c.Tag == "EntityDescriptor" && c.NamespaceURI() == mdNS {
				ents = append(ents, c)
			}
		}
		if len(ents) != 1 {
			return nil, &ErrMetadata{"Metadata memuat beberapa entitas. Unggah metadata satu penyedia saja."}
		}
		d := etree.NewDocument()
		d.SetRoot(ents[0].Copy())
		b, err := d.WriteToBytes()
		if err != nil {
			return nil, &ErrMetadata{"Metadata bukan XML yang valid."}
		}
		data = b
	default:
		return nil, &ErrMetadata{"Ini bukan metadata SAML."}
	}
	var ed saml.EntityDescriptor
	if err := xml.Unmarshal(data, &ed); err != nil {
		return nil, &ErrMetadata{"Metadata tidak bisa dibaca."}
	}
	if len(ed.IDPSSODescriptors) == 0 {
		return nil, &ErrMetadata{"Metadata ini bukan milik penyedia identitas (IdP)."}
	}
	info := &MetadataInfo{EntityID: strings.TrimSpace(ed.EntityID), Certs: []string{}}
	for _, d := range ed.IDPSSODescriptors {
		for _, sso := range d.SingleSignOnServices {
			if sso.Binding == saml.HTTPRedirectBinding && info.SSOURL == "" {
				info.SSOURL = strings.TrimSpace(sso.Location)
			}
		}
		for _, kd := range d.KeyDescriptors {
			if kd.Use != "" && kd.Use != "signing" {
				continue
			}
			for _, c := range kd.KeyInfo.X509Data.X509Certificates {
				pemText, err := NormalizeCert(c.Data)
				if err != nil {
					continue
				}
				dup := false
				for _, x := range info.Certs {
					dup = dup || x == pemText
				}
				if !dup && len(info.Certs) < MaxCerts {
					info.Certs = append(info.Certs, pemText)
				}
			}
		}
	}
	switch {
	case info.EntityID == "":
		return nil, &ErrMetadata{"Metadata tidak punya entityID."}
	case info.SSOURL == "":
		return nil, &ErrMetadata{"Metadata tidak punya SingleSignOnService dengan binding HTTP-Redirect."}
	case len(info.Certs) == 0:
		return nil, &ErrMetadata{"Metadata tidak punya sertifikat penandatangan."}
	}
	return info, nil
}

// FetchMetadata gets metadata from an https URL with client (whose transport is the public-only egress guard): 10 s,
// at most 1 MiB, redirects only to the same host over https.
func FetchMetadata(ctx context.Context, client *http.Client, raw string) ([]byte, error) {
	u, err := url.Parse(raw)
	if err != nil || !SecureURL(raw) {
		return nil, &ErrMetadata{"Alamat metadata harus https."}
	}
	c := *client
	c.Timeout = 10 * time.Second
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("too many redirects")
		}
		if req.URL.Host != u.Host || (req.URL.Scheme != "https" && req.URL.Scheme != u.Scheme) {
			return errors.New("redirect to another host")
		}
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return nil, &ErrMetadata{"Alamat metadata tidak valid."}
	}
	req.Header.Set("Accept", "application/samlmetadata+xml, application/xml, text/xml")
	resp, err := c.Do(req)
	if err != nil {
		return nil, &ErrMetadata{"Metadata tidak bisa diambil dari alamat itu."}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, &ErrMetadata{fmt.Sprintf("Alamat metadata menjawab %d.", resp.StatusCode)}
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, MaxMetadata+1))
	if err != nil {
		return nil, &ErrMetadata{"Metadata tidak bisa diambil dari alamat itu."}
	}
	if len(b) > MaxMetadata {
		return nil, &ErrMetadata{"Metadata terlalu besar (maksimal 1 MiB)."}
	}
	return b, nil
}
