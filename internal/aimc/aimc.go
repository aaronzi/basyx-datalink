// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

// Package aimc reads the mapping configurations of an Asset Interfaces
// Mapping Configuration (IDTA 02027) 2.0 submodel.
package aimc

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/eclipse-aascw/aas-core3.2-golang/types"
	"github.com/eclipse-basyx/basyx-datalink/internal/aasutil"
)

const (
	prefix = "https://admin-shell.io/idta/AssetInterfacesMappingConfiguration/"
	// SemanticID is the semantic ID of AIMC 2.0 submodels.
	SemanticID = prefix + "2/0/Submodel"
	// SemanticID10 is the semantic ID of AIMC 1.0 submodels, which DataLink
	// does not run.
	SemanticID10     = prefix + "1/0/Submodel"
	configurations   = prefix + "1/0/MappingConfigurations"
	configuration    = prefix + "2/0/MappingConfiguration"
	defaultPolling   = configuration + "/DefaultPollingInterval"
	transformation   = configuration + "/Transformation"
	sources          = configuration + "/Sources"
	sourceRef        = configuration + "/Source/Source"
	sourceID         = configuration + "/Source/SourceId"
	sourcePolling    = configuration + "/Source/PollingInterval"
	sinks            = configuration + "/Sinks"
	sinkRef          = configuration + "/Sink/Sink"
	sinkID           = configuration + "/Sink/SinkId"
	configurationsID = "MappingConfigurations"
)

// Mapping is one MappingConfiguration.
type Mapping struct {
	Index          int
	DefaultPolling time.Duration // 0 if not set
	Lua            string        // the Transformation, "" if none
	Sources        []Source
	Sinks          []Sink
	// Ordered is orderRelevant of the Sinks list, true if it is missing.
	// DataLink writes the sinks of a mapping that writes to devices in their
	// order if it is true, a BaSyx extension: the template sets it to false.
	Ordered  bool
	Findings []string // problems that make the mapping invalid

	// Element is the MappingConfiguration itself, for fingerprints.
	Element types.ISubmodelElement
}

// Source is one entry of Sources.
type Source struct {
	ID      string
	Ref     types.IReference
	Polling time.Duration // 0 if not set
}

// Sink is one entry of Sinks.
type Sink struct {
	ID  string
	Ref types.IReference
}

// Parse reads the mapping configurations of the submodel. Problems of one
// mapping are its findings; Parse fails only if the submodel has no list of
// mapping configurations.
func Parse(submodel types.ISubmodel) ([]Mapping, error) {
	list := aasutil.Child(submodel.SubmodelElements(), configurations, configurationsID)
	if list == nil {
		return nil, fmt.Errorf("AIMC %s has no %s", submodel.ID(), configurationsID)
	}
	var result []Mapping
	for i, mc := range aasutil.Children(list) {
		result = append(result, ParseMapping(i, mc))
	}
	return result, nil
}

// ParseMapping reads one MappingConfiguration, the index-th of its AIMC.
func ParseMapping(index int, element types.ISubmodelElement) Mapping {
	m := Mapping{Index: index, Element: element}
	children := aasutil.Children(element)
	var err error
	if m.DefaultPolling, err = seconds(aasutil.PropertyValue(children, defaultPolling, "DefaultPollingInterval")); err != nil {
		m.Findings = append(m.Findings, "DefaultPollingInterval: "+err.Error())
	}
	if blob, ok := aasutil.Child(children, transformation, "Transformation").(types.IBlob); ok {
		m.Lua = string(blob.Value())
		// Read as no transformation, IDs that happen to pair would be written raw.
		if strings.TrimSpace(m.Lua) == "" {
			m.Findings = append(m.Findings, "Transformation has no value")
		}
	}

	sourceIDs := map[string]bool{}
	for i, s := range aasutil.Children(aasutil.Child(children, sources, "Sources")) {
		c := aasutil.Children(s)
		src := Source{ID: aasutil.PropertyValue(c, sourceID, "SourceId"), Ref: refOf(c, sourceRef, "Source")}
		if src.Polling, err = seconds(aasutil.PropertyValue(c, sourcePolling, "PollingInterval")); err != nil {
			m.Findings = append(m.Findings, fmt.Sprintf("Sources[%d].PollingInterval: %v", i, err))
		}
		switch {
		case src.ID == "":
			m.Findings = append(m.Findings, fmt.Sprintf("Sources[%d] has no SourceId", i))
		case sourceIDs[src.ID]:
			m.Findings = append(m.Findings, fmt.Sprintf("SourceId %q is used twice", src.ID))
		}
		if src.Ref == nil {
			m.Findings = append(m.Findings, fmt.Sprintf("Sources[%d] has no reference", i))
		}
		sourceIDs[src.ID] = true
		m.Sources = append(m.Sources, src)
	}

	sinkIDs := map[string]bool{}
	sinkList := aasutil.Child(children, sinks, "Sinks")
	if l, ok := sinkList.(types.ISubmodelElementList); ok {
		// Missing, orderRelevant is true in the metamodel.
		m.Ordered = l.OrderRelevantOrDefault()
	}
	for i, s := range aasutil.Children(sinkList) {
		c := aasutil.Children(s)
		snk := Sink{ID: aasutil.PropertyValue(c, sinkID, "SinkId"), Ref: refOf(c, sinkRef, "Sink")}
		switch {
		case snk.ID == "":
			m.Findings = append(m.Findings, fmt.Sprintf("Sinks[%d] has no SinkId", i))
		case sinkIDs[snk.ID]:
			m.Findings = append(m.Findings, fmt.Sprintf("SinkId %q is used twice", snk.ID))
		}
		if snk.Ref == nil {
			m.Findings = append(m.Findings, fmt.Sprintf("Sinks[%d] has no reference", i))
		}
		sinkIDs[snk.ID] = true
		m.Sinks = append(m.Sinks, snk)
	}

	if len(m.Sources) == 0 || len(m.Sinks) == 0 {
		m.Findings = append(m.Findings, "a mapping needs at least one source and one sink")
	}
	if m.Lua == "" {
		for id := range sourceIDs {
			if !sinkIDs[id] {
				m.Findings = append(m.Findings, fmt.Sprintf("without a transformation, SourceId %q needs a sink with the same ID", id))
			}
		}
		for id := range sinkIDs {
			if !sourceIDs[id] {
				m.Findings = append(m.Findings, fmt.Sprintf("without a transformation, SinkId %q needs a source with the same ID", id))
			}
		}
	}
	return m
}

func refOf(children []types.ISubmodelElement, semanticID, idShort string) types.IReference {
	if r, ok := aasutil.Child(children, semanticID, idShort).(types.IReferenceElement); ok {
		return r.Value()
	}
	return nil
}

// seconds reads an xs:double number of seconds; "" gives 0.
func seconds(value string) (time.Duration, error) {
	if value == "" {
		return 0, nil
	}
	s, err := strconv.ParseFloat(value, 64)
	if err != nil || !(s > 0 && s <= 1e6) { // also refuses NaN
		return 0, fmt.Errorf("%q is not a positive number of seconds", value)
	}
	return time.Duration(s * float64(time.Second)), nil
}
