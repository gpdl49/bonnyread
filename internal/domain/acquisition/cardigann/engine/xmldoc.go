package engine

import (
	"encoding/xml"
	"errors"
	"io"
	"regexp"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/text/encoding/htmlindex"
)

// parseXMLBounded parses an XML response into the node tree the CSS matcher
// reads, under the same node and depth limits as parseHTMLBounded. Elements
// and attributes keep their case and are named by their local name, so
// torznab:attr is selected as attr. body is already UTF-8 (see decodeXML).
func parseXMLBounded(body string) (doc *html.Node, kind string) {
	dec := xml.NewDecoder(strings.NewReader(body))
	dec.Entity = xml.HTMLEntity
	dec.CharsetReader = func(_ string, input io.Reader) (io.Reader, error) { return input, nil }
	doc = &html.Node{Type: html.DocumentNode}
	current, nodes, depth := doc, 1, 0
	for {
		token, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, "response-xml"
		}
		switch t := token.(type) {
		case xml.StartElement:
			n := &html.Node{Type: html.ElementNode, Data: t.Name.Local}
			for _, a := range t.Attr {
				if a.Name.Space != "xmlns" && a.Name.Local != "xmlns" {
					n.Attr = append(n.Attr, html.Attribute{Key: a.Name.Local, Val: a.Value})
				}
			}
			current.AppendChild(n)
			current = n
			nodes, depth = nodes+1, depth+1
		case xml.EndElement:
			current = current.Parent
			depth--
		case xml.CharData:
			if current != doc {
				current.AppendChild(&html.Node{Type: html.TextNode, Data: string(t)})
				nodes++
			}
		}
		if nodes > maxHTMLNodes || depth > maxHTMLDepth {
			return nil, "response-limit"
		}
	}
	if doc.FirstChild == nil {
		return nil, "response-xml"
	}
	return doc, ""
}

var xmlCharset = regexp.MustCompile(`^\s*<\?xml[^>]*?\sencoding\s*=\s*["']([A-Za-z0-9._-]+)["']`)

// decodeXML converts an XML body to UTF-8: from the definition's encoding when
// that names another one, else from the charset the XML declaration names.
func (d *Definition) decodeXML(body []byte) []byte {
	if d.encoding != "" && !strings.EqualFold(d.encoding, "UTF-8") {
		return d.decode(body)
	}
	if m := xmlCharset.FindSubmatch(body[:min(len(body), 256)]); m != nil {
		if e, err := htmlindex.Get(string(m[1])); err == nil {
			if out, err := e.NewDecoder().Bytes(body); err == nil {
				return out
			}
		}
	}
	return body
}
