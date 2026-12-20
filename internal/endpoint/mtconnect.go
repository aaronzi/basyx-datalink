// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package endpoint

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strings"
)

// One /current request supplies all the data items polled together. Index
// the response once, leaving the AID type conversion to each source.
type mtSnapshot map[string]mtValue

type mtValue struct {
	text    string
	problem string
}

type mtObservation struct {
	XMLName     xml.Name
	ID          string     `xml:"dataItemId,attr"`
	Text        string     `xml:",chardata"`
	Children    []struct{} `xml:",any"`
	SampleCount string     `xml:"sampleCount,attr"`
	Count       string     `xml:"count,attr"`
}

type mtGroup struct {
	Items []mtObservation `xml:",any"`
}

func parseMTConnect(body []byte) (mtSnapshot, error) {
	var document struct {
		XMLName    xml.Name `xml:"MTConnectStreams"`
		Components []struct {
			Samples   mtGroup
			Events    mtGroup
			Condition mtGroup
		} `xml:"Streams>DeviceStream>ComponentStream"`
	}
	body = bytes.TrimPrefix(body, []byte("\uFEFF"))
	decoder := xml.NewDecoder(bytes.NewReader(body))
	// Require one complete document, with only XML metadata and whitespace
	// outside its root. Decode alone would skip leading text and ignore a tail.
	for {
		tok, err := decoder.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, errors.New("invalid MTConnect XML")
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if document.XMLName.Local != "" || decoder.DecodeElement(&document, &t) != nil {
				return nil, errors.New("expected one MTConnectStreams XML snapshot")
			}
			continue
		case xml.Comment, xml.ProcInst:
			continue
		case xml.CharData:
			if len(bytes.TrimSpace(t)) == 0 {
				continue
			}
		}
		return nil, errors.New("unexpected content outside MTConnectStreams")
	}
	if len(document.Components) == 0 {
		return nil, errors.New("missing MTConnect component streams")
	}
	snapshot := mtSnapshot{}
	for _, component := range document.Components {
		snapshot.add(component.Samples, false)
		snapshot.add(component.Events, false)
		snapshot.add(component.Condition, true)
	}
	return snapshot, nil
}

func (s mtSnapshot) add(group mtGroup, condition bool) {
	for _, item := range group.Items {
		if item.ID == "" {
			continue
		}
		v := mtValue{text: item.Text}
		_, duplicate := s[item.ID]
		switch {
		case duplicate:
			v.problem = "multiple current observations"
		case condition && item.XMLName.Local == "Unavailable", !condition && strings.TrimSpace(item.Text) == "UNAVAILABLE":
			v.problem = "UNAVAILABLE"
		case len(item.Children) > 0 || item.SampleCount != "" || item.Count != "":
			v.problem = "expected a scalar observation"
		case condition:
			// The condition level is the element name. Its text is a description.
			v.text = item.XMLName.Local
		}
		s[item.ID] = v
	}
}

func (s mtSnapshot) value(id, typ string) (any, error) {
	v, ok := s[id]
	if !ok {
		return nil, fmt.Errorf("MTConnect data item %q is missing from current", id)
	}
	if v.problem != "" {
		return nil, fmt.Errorf("MTConnect data item %q: %s", id, v.problem)
	}
	if typ != "string" {
		v.text = strings.TrimSpace(v.text)
	}
	return convert(v.text, typ)
}
