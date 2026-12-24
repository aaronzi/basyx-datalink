// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

// Package aasclient reaches submodels by their IDs: in one submodel
// repository, or at the endpoints that the AAS and submodel registries list
// for them.
package aasclient

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/eclipse-aascw/aas-client3.2-golang/aasregistry"
	"github.com/eclipse-aascw/aas-client3.2-golang/client"
	"github.com/eclipse-aascw/aas-client3.2-golang/submodel"
	"github.com/eclipse-aascw/aas-client3.2-golang/submodelregistry"
	"github.com/eclipse-aascw/aas-client3.2-golang/submodelrepository"
	"github.com/eclipse-aascw/aas-core3.2-golang/types"

	"github.com/eclipse-basyx/basyx-datalink/internal/secrets"
)

// Submodels reads and writes submodels by ID.
type Submodels interface {
	// List gives the IDs of the submodels with each semantic ID.
	List(ctx context.Context, semanticIDs ...string) (map[string][]string, error)
	// Get reads a submodel, with the values of its Blobs if blobs is set.
	Get(ctx context.Context, id string, blobs bool) (types.ISubmodel, error)
	// Value reads the value of an element.
	Value(ctx context.Context, id, path string) (types.JsonValue, error)
	// Patch writes the value of an element.
	Patch(ctx context.Context, id, path string, element types.ISubmodelElement) error
	// Where tells which server the submodel is on, as far as known, so that
	// an outage of one server fails only the submodels on it.
	Where(id string) string
}

// ErrNoEndpoint is the error for a submodel that the registries list without
// an endpoint DataLink may call, and ErrNotRegistered for one they do not
// list. Both are problems of the submodel, not of the registries.
var (
	ErrNoEndpoint    = errors.New("no usable endpoint")
	ErrNotRegistered = errors.New("not registered")
)

// Repository is one submodel repository.
type Repository struct {
	Server client.Server
}

// List lists the submodels with each semantic ID, filtered by the repository.
func (r Repository) List(ctx context.Context, semanticIDs ...string) (map[string][]string, error) {
	out := map[string][]string{}
	for _, semanticID := range semanticIDs {
		ref := types.NewReference(types.ReferenceTypesExternalReference, []types.IKey{
			types.NewKey(types.KeyTypesGlobalReference, semanticID),
		})
		pages := client.All(func(cursor *string) (types.IGetReferencesResult, error) {
			return submodelrepository.GetAllSubmodelsReference(ctx, r.Server, &submodelrepository.GetAllSubmodelsReferenceOptions{
				SemanticID: ref, Cursor: cursor,
			})
		})
		for ref, err := range pages {
			if err != nil {
				return nil, fmt.Errorf("listing submodels with semantic ID %s: %w", semanticID, err)
			}
			if keys := ref.Keys(); len(keys) > 0 {
				out[semanticID] = append(out[semanticID], keys[len(keys)-1].Value())
			}
		}
	}
	return out, nil
}

// Get reads a submodel from the repository.
func (r Repository) Get(ctx context.Context, id string, blobs bool) (types.ISubmodel, error) {
	var options *submodelrepository.GetSubmodelByIDOptions
	if blobs {
		options = &submodelrepository.GetSubmodelByIDOptions{Extent: new(types.ExtentWithBlobValue)}
	}
	return submodelrepository.GetSubmodelByID(ctx, r.Server, id, options)
}

// Value reads the value of an element from the repository.
func (r Repository) Value(ctx context.Context, id, path string) (types.JsonValue, error) {
	return submodelrepository.GetSubmodelElementByPathValueOnly(ctx, r.Server, id, path, nil)
}

// Where is the same for all submodels: the repository.
func (r Repository) Where(string) string { return r.Server.BaseURL }

// Patch writes the value of an element in the repository.
func (r Repository) Patch(ctx context.Context, id, path string, element types.ISubmodelElement) error {
	return submodelrepository.PatchSubmodelElementByPathValueOnly(ctx, r.Server, id, path, element)
}

// Replace writes a complete element at the given path in a fixed repository.
func (r Repository) Replace(ctx context.Context, id, path string, element types.ISubmodelElement) error {
	return submodelrepository.PutSubmodelElementByPath(ctx, r.Server, id, path, element)
}

// Registries are an AAS registry, a submodel registry or both. A submodel is
// reached at the endpoint of its descriptor, which List remembers and Get
// looks up in the submodel registry if List did not see it.
type Registries struct {
	AAS      client.Server // BaseURL empty if there is no AAS registry
	Submodel client.Server // BaseURL empty if there is no submodel registry
	// HTTPClient calls the endpoints; it must have a timeout.
	HTTPClient *http.Client
	// Origins are the origins, such as https://aas.example.com, of the
	// endpoints DataLink calls, also after a redirect. Endpoints are content,
	// and DataLink's identity must not be sent anywhere a descriptor says.
	Origins []string
	Log     *slog.Logger

	mu        sync.Mutex
	endpoints map[string]endpoint // by submodel ID, from the last List
	verified  map[string]string   // submodel ID to the href that served it
	once      sync.Once
	client    *http.Client // HTTPClient, refusing redirects to other origins
}

type endpoint struct {
	href string
	err  error // if the descriptor has no usable endpoint
}

// List lists the descriptors of both registries, keeps those with one of
// the semantic IDs, and remembers the endpoint of every submodel. A submodel
// is often listed several times: on its own and in the shells that refer to
// it. The submodel registry decides its endpoint: BaSyx Go writes the
// descriptors in shells with the endpoint of the AAS repository, also for
// submodels held elsewhere, and without the semantic ID. A descriptor in a
// shell gives the endpoint only of a submodel the submodel registry does not
// list. Every semantic ID of any of its descriptors counts.
func (r *Registries) List(ctx context.Context, semanticIDs ...string) (map[string][]string, error) {
	var own, inShells []types.ISubmodelDescriptor
	if r.Submodel.BaseURL != "" {
		pages := client.All(func(cursor *string) (types.IGetSubmodelDescriptorsResult, error) {
			return submodelregistry.GetAllSubmodelDescriptors(ctx, r.Submodel,
				&submodelregistry.GetAllSubmodelDescriptorsOptions{Cursor: cursor})
		})
		for d, err := range pages {
			if err != nil {
				return nil, fmt.Errorf("listing submodel descriptors: %w", err)
			}
			own = append(own, d)
		}
	}
	if r.AAS.BaseURL != "" {
		pages := client.All(func(cursor *string) (types.IGetAssetAdministrationShellDescriptorsResult, error) {
			return aasregistry.GetAllAssetAdministrationShellDescriptors(ctx, r.AAS,
				&aasregistry.GetAllAssetAdministrationShellDescriptorsOptions{Cursor: cursor})
		})
		for shell, err := range pages {
			if err != nil {
				return nil, fmt.Errorf("listing shell descriptors: %w", err)
			}
			inShells = append(inShells, shell.SubmodelDescriptors()...)
		}
	}

	endpoints := map[string]endpoint{}
	semantic := map[string]map[string]bool{} // submodel ID to the last keys of its semantic IDs
	registered := map[string]bool{}          // in the submodel registry
	without := 0                             // descriptors without a semantic ID
	for i, d := range append(own, inShells...) {
		if d == nil {
			continue
		}
		id := d.ID()
		if i < len(own) {
			registered[id] = true
		}
		if e, ok := endpoints[id]; !ok || (e.err != nil && !registered[id]) {
			endpoints[id] = r.pick(d)
		}
		s := lastKey(d.SemanticID())
		if s == "" {
			without++
			continue
		}
		if semantic[id] == nil {
			semantic[id] = map[string]bool{}
		}
		semantic[id][s] = true
	}
	out := map[string][]string{}
	for id, ss := range semantic {
		for _, want := range semanticIDs {
			if ss[want] {
				out[want] = append(out[want], id)
			}
		}
	}
	if r.Submodel.BaseURL == "" && without > 0 && r.Log != nil {
		r.Log.Warn("submodel descriptors without a semantic ID were left out; BaSyx Go writes them so in shell descriptors, and needs aas.submodelRegistry",
			"descriptors", without)
	}
	r.mu.Lock()
	r.endpoints = endpoints
	maps.DeleteFunc(r.verified, func(id, _ string) bool { _, ok := endpoints[id]; return !ok })
	r.mu.Unlock()
	return out, nil
}

// Get reads a submodel at its endpoint, which must serve the submodel of
// the descriptor.
func (r *Registries) Get(ctx context.Context, id string, blobs bool) (types.ISubmodel, error) {
	server, err := r.server(ctx, id)
	if err != nil {
		return nil, err
	}
	var options *submodel.GetSubmodelOptions
	if blobs {
		options = &submodel.GetSubmodelOptions{Extent: new(types.ExtentWithBlobValue)}
	}
	sm, err := submodel.GetSubmodel(ctx, server, options)
	if err != nil {
		return nil, err
	}
	return sm, r.verify(id, server.BaseURL, sm.ID())
}

// Value reads the value of an element at the submodel's endpoint.
func (r *Registries) Value(ctx context.Context, id, path string) (types.JsonValue, error) {
	value, _, err := r.ValueAt(ctx, id, path)
	return value, err
}

// ValueAt also returns the endpoint selected for this GET. Discovery can
// change it again before the response arrives.
func (r *Registries) ValueAt(ctx context.Context, id, path string) (types.JsonValue, string, error) {
	server, err := r.checked(ctx, id)
	if err != nil {
		return nil, server.BaseURL, err
	}
	value, err := submodel.GetSubmodelElementByPathValueOnly(ctx, server, path, nil)
	return value, server.BaseURL, err
}

// Patch writes the value of an element at the submodel's endpoint.
func (r *Registries) Patch(ctx context.Context, id, path string, element types.ISubmodelElement) error {
	_, err := r.PatchAt(ctx, id, path, element)
	return err
}

// PatchAt also returns the endpoint selected for this PATCH.
func (r *Registries) PatchAt(ctx context.Context, id, path string, element types.ISubmodelElement) (string, error) {
	server, err := r.checked(ctx, id)
	if err != nil {
		return server.BaseURL, err
	}
	return server.BaseURL, submodel.PatchSubmodelElementByPathValueOnly(ctx, server, path, element)
}

// Endpoint gives the full currently known submodel endpoint, or an empty
// string if unresolved. Two endpoints may have the same origin.
func (r *Registries) Endpoint(id string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.endpoints[id].href
}

// Where gives the origin of the submodel's endpoint, or the submodel
// registry's if it is not known yet.
func (r *Registries) Where(id string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if e, ok := r.endpoints[id]; ok {
		return secrets.Origin(e.href)
	}
	return secrets.Origin(r.Submodel.BaseURL)
}

// verify checks that the submodel at the href has the ID of its
// descriptor, and remembers the href if it has.
func (r *Registries) verify(id, href, got string) error {
	if got != id {
		return fmt.Errorf("%w: %s serves the submodel %s", ErrNoEndpoint, href, got)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.verified == nil {
		r.verified = map[string]string{}
	}
	r.verified[id] = href
	return nil
}

// checked is server, with the endpoint verified first if it has not served
// the submodel yet, such as after a descriptor changed: an element is read
// or written at the endpoint only if it serves the submodel of the
// descriptor.
func (r *Registries) checked(ctx context.Context, id string) (client.Server, error) {
	server, err := r.server(ctx, id)
	if err != nil {
		return client.Server{}, err
	}
	r.mu.Lock()
	verified := r.verified[id] == server.BaseURL
	r.mu.Unlock()
	if verified {
		return server, nil
	}
	metadata, err := submodel.GetSubmodelMetadata(ctx, server)
	if err != nil {
		return server, err
	}
	return server, r.verify(id, server.BaseURL, metadata.ID())
}

// server gives the client of the submodel's endpoint: the one List saw, or
// else the one the submodel registry has now, such as for a submodel
// created since.
func (r *Registries) server(ctx context.Context, id string) (client.Server, error) {
	r.mu.Lock()
	e, ok := r.endpoints[id]
	r.mu.Unlock()
	if !ok {
		if r.Submodel.BaseURL == "" {
			return client.Server{}, fmt.Errorf("%w: the AAS registry lists no descriptor for the submodel", ErrNotRegistered)
		}
		d, err := submodelregistry.GetSubmodelDescriptorByID(ctx, r.Submodel, id)
		if errors.Is(err, client.ErrNotFound) {
			return client.Server{}, fmt.Errorf("%w: the registries list no descriptor for the submodel", ErrNotRegistered)
		}
		if err != nil {
			return client.Server{}, fmt.Errorf("reading the submodel's descriptor: %w", err)
		}
		e = r.pick(d)
		r.mu.Lock()
		if r.endpoints == nil {
			r.endpoints = map[string]endpoint{}
		}
		if newer, ok := r.endpoints[id]; ok {
			e = newer // from a List since
		} else {
			r.endpoints[id] = e
		}
		r.mu.Unlock()
	}
	if e.err != nil {
		return client.Server{}, e.err
	}
	return client.Server{HTTPClient: r.endpointClient(), BaseURL: e.href}, nil
}

// endpointClient is HTTPClient, refusing redirects that leave the origins.
func (r *Registries) endpointClient() *http.Client {
	r.once.Do(func() {
		c := &http.Client{Timeout: 30 * time.Second}
		if r.HTTPClient != nil {
			copied := *r.HTTPClient
			c = &copied
		}
		c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
			if !slices.Contains(r.Origins, secrets.Origin(req.URL.String())) {
				return fmt.Errorf("%w: a redirect to %s, which is not in aas.origins", ErrNoEndpoint, secrets.Origin(req.URL.String()))
			}
			if len(via) >= 10 {
				return errors.New("stopped after 10 redirects")
			}
			return nil
		}
		r.client = c
	})
	return r.client
}

// pick gives the first endpoint of the descriptor with a submodel interface
// of Part 2 (SUBMODEL-3.x, whose operations DataLink uses are the same), no
// subprotocol, and an allowed origin. The href must be a plain URL: the
// client appends the paths of the operations to it, and a query or fragment
// would make every request go to one fixed resource.
func (r *Registries) pick(d types.ISubmodelDescriptor) endpoint {
	var refused []string
	for _, e := range d.Endpoints() {
		if e == nil || e.ProtocolInformation() == nil || !strings.HasPrefix(e.Interface(), "SUBMODEL-3.") {
			continue
		}
		info := e.ProtocolInformation()
		if sub := info.Subprotocol(); sub != nil && *sub != "" {
			continue // such as OPC UA Basic SOAP, not the HTTP API
		}
		href := info.Href()
		origin := secrets.Origin(href)
		u, err := url.Parse(href)
		if err != nil || strings.ContainsAny(href, "?#") || u.User != nil ||
			(!strings.HasPrefix(origin, "http://") && !strings.HasPrefix(origin, "https://")) {
			refused = append(refused, href)
			continue
		}
		if slices.Contains(r.Origins, origin) {
			return endpoint{href: href}
		}
		refused = append(refused, origin)
	}
	if len(refused) > 0 {
		return endpoint{err: fmt.Errorf("%w: %s not usable or not in aas.origins", ErrNoEndpoint, strings.Join(refused, ", "))}
	}
	return endpoint{err: fmt.Errorf("%w: the descriptor has no SUBMODEL-3.x endpoint", ErrNoEndpoint)}
}

func lastKey(ref types.IReference) string {
	if ref == nil || len(ref.Keys()) == 0 {
		return ""
	}
	keys := ref.Keys()
	return keys[len(keys)-1].Value()
}
