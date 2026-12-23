// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package plan

import (
	"fmt"

	"github.com/eclipse-basyx/basyx-datalink/internal/dataquality"
)

// Companion reserves an operator-provisioned submodel and pins each writer.
type Companion struct {
	Submodel       string             `yaml:"submodel"`
	AllowValueCopy bool               `yaml:"allowValueCopy"`
	Entries        map[string]Binding `yaml:"entries"`
}

// Binding authorizes one mapping output and its expected Property.
type Binding struct {
	Mapping string              `yaml:"mapping"`
	Sink    string              `yaml:"sink"`
	Target  dataquality.Address `yaml:"target"`
}

// Reserve the scalar even on replicas that do not own the configured AIMC.
func (c Companion) bind(p *Plan, s *Sink) {
	for name, b := range c.Entries {
		if s.Device == nil && s.Submodel == b.Target.Submodel && !dataquality.CanonicalPath(s.Path) {
			p.Findings = append(p.Findings, "noncanonical path in reserved target submodel")
			return
		}
		match := p.ID == b.Mapping && s.ID == b.Sink
		if s.Device == nil && s.Submodel == b.Target.Submodel && s.Path == b.Target.Path {
			if !match {
				p.Findings = append(p.Findings, fmt.Sprintf("sink %q conflicts with a reserved dataQuality target", s.ID))
			} else {
				s.Entry = name
			}
		} else if match {
			p.Findings = append(p.Findings, fmt.Sprintf("sink %q does not match its dataQuality target", s.ID))
		}
	}
}
