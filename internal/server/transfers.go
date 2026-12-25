package server

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sammwyy/startship/internal/store"
)

type transferRef struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

type transferResource struct {
	transferRef
	Name string `json:"name"`
}

type transferPlanResource struct {
	transferResource
	VolumeID string `json:"volume_id,omitempty"`
}

type transferVolumeCheck struct {
	transferResource
	VolumeKey         string             `json:"volume_key,omitempty"`
	Status            string             `json:"status"`
	Workloads         []transferResource `json:"workloads"`
	UnlistedWorkloads int                `json:"unlisted_workloads"`
}

type transferOption struct {
	service transferNode
	volume  transferNode
}

type transferInput struct {
	Resource     transferRef    `json:"resource"`
	Destination  string         `json:"destination_workspace_id"`
	Include      *[]transferRef `json:"include"`
	PlanID       string         `json:"plan_id"`
	DetachRoutes bool           `json:"detach_routes"`
}

type transferNode struct {
	transferResource
	project Record
	service Service
	volume  Volume
	app     recipeApp
}

func (n transferNode) workspace() string {
	switch n.Kind {
	case "projects":
		return projectWorkspace(n.project)
	case "services":
		return n.service.WorkspaceID
	case "volumes":
		return n.volume.WorkspaceID
	default:
		return n.app.WorkspaceID
	}
}

func (a *Server) transferNode(ref transferRef) (transferNode, error) {
	n := transferNode{transferResource: transferResource{transferRef: ref}}
	var err error
	switch ref.Kind {
	case "projects":
		n.project, err = a.store.Get(ref.ID)
		if err == nil && n.project.Kind != ref.Kind {
			err = sql.ErrNoRows
		}
		n.Name = n.project.Name
	case "apps":
		n.app, err = getResource[recipeApp](a, "recipe_apps", ref.ID)
		n.Name = n.app.Name
	case "services":
		n.service, err = getResource[Service](a, "services", ref.ID)
		n.Name = n.service.Name
	case "volumes":
		n.volume, err = getResource[Volume](a, "volumes", ref.ID)
		n.Name = n.volume.Name
	default:
		err = sql.ErrNoRows
	}
	return n, err
}

func (a *Server) transferGraph(root transferNode) []transferNode {
	ws := root.workspace()
	edges := map[transferRef][]transferRef{}
	link := func(from transferRef, kind, id string) {
		if id != "" {
			to := transferRef{kind, id}
			edges[from] = append(edges[from], to)
			edges[to] = append(edges[to], from)
		}
	}
	for _, s := range listResources[Service](a, "services", ws) {
		from := transferRef{"services", s.ID}
		link(from, "volumes", s.VolumeID)
	}
	for _, c := range a.connections(ws) {
		link(transferRef{c.From.Kind + "s", c.From.ID}, c.To.Kind+"s", c.To.ID)
	}
	for _, v := range listResources[Volume](a, "volumes", ws) {
		from := transferRef{"volumes", v.ID}
		link(from, "projects", v.ProjectID)
		link(from, "services", v.ServiceID)
	}
	for _, b := range a.transferBindings(ws) {
		link(transferRef{"projects", b.project}, "services", b.service)
	}
	result := []transferNode{root}
	seen := map[transferRef]bool{root.transferRef: true}
	for i := 0; i < len(result); i++ {
		for _, ref := range edges[result[i].transferRef] {
			if seen[ref] {
				continue
			}
			seen[ref] = true
			if n, err := a.transferNode(ref); err == nil && n.workspace() == ws {
				result = append(result, n)
			}
		}
	}
	return result
}

func (a *Server) transferOptions(root transferNode, graph []transferNode) []transferOption {
	if root.Kind != "apps" && root.Kind != "projects" {
		return nil
	}
	linked := map[string]bool{}
	for _, n := range graph {
		if n.Kind == "services" {
			linked[n.ID] = true
		}
	}
	var options []transferOption
	for _, s := range listResources[Service](a, "services", root.workspace()) {
		if linked[s.ID] {
			continue
		}
		option := transferOption{service: transferNode{
			transferResource: transferResource{transferRef{"services", s.ID}, s.Name},
			service:          s,
		}}
		if s.VolumeID != "" {
			v, err := a.transferNode(transferRef{"volumes", s.VolumeID})
			if err == nil && v.workspace() == root.workspace() {
				option.volume = v
			}
		}
		options = append(options, option)
	}
	return options
}

type transferBinding struct{ project, service, alias string }

func (a *Server) transferBindings(ws string) []transferBinding {
	rows, err := a.store.DB.Query(`SELECT e.project_id,b.service_id,b.alias FROM environment_service_bindings b
		JOIN environments e ON e.id=b.environment_id WHERE b.workspace_id=? ORDER BY b.id`, ws)
	if err != nil {
		return nil
	}
	defer rows.Close()
	out := []transferBinding{}
	for rows.Next() {
		var b transferBinding
		if rows.Scan(&b.project, &b.service, &b.alias) == nil {
			out = append(out, b)
		}
	}
	return out
}

func (n transferNode) sourceAllowed(x *access) bool {
	ws := n.workspace()
	switch n.Kind {
	case "projects":
		return x.can(n.project, "project.view") && x.can(n.project, "project.delete") &&
			(len(n.project.Env) == 0 || x.can(n.project, "project.environment")) &&
			(n.project.GitToken == "" && n.project.GitHub == nil && n.project.SourceArchiveID == "" || x.can(n.project, "project.source"))
	case "apps":
		return x.at(ws, "")["apps.manage"]
	case "volumes":
		return x.at(ws, "")["services.manage"] && n.volume.Purpose == "" &&
			x.a.resourceProject(x, ws, n.volume.ProjectID, n.volume.MountPath)
	default:
		return x.at(ws, "")["services.manage"]
	}
}

func (n transferNode) destinationAllowed(x *access, id string) bool {
	key := map[string]string{"projects": "projects.create", "apps": "apps.manage", "services": "services.manage", "volumes": "services.manage"}[n.Kind]
	return x.at(id, "")[key]
}

func (a *Server) transfersAPI(w http.ResponseWriter, r *http.Request, p []string, uid string, x *access) bool {
	if p[1] != "transfers" {
		return false
	}
	if len(p) != 3 || !slices.Contains([]string{"plan", "volume-check", "copy", "move"}, p[2]) {
		fail(w, 404, "unknown transfer operation")
		return true
	}
	if r.Method != "POST" {
		fail(w, 405, "method not allowed")
		return true
	}
	var in transferInput
	if decodeMutationBody(w, r, &in) != nil || in.Resource.ID == "" {
		fail(w, 400, "invalid transfer request")
		return true
	}
	a.transferMu.Lock()
	defer a.transferMu.Unlock()
	a.resourcesMu.Lock()
	defer a.resourcesMu.Unlock()
	networkingMu.Lock()
	defer networkingMu.Unlock()
	root, err := a.transferNode(in.Resource)
	if err != nil || root.workspace() == "" || !x.memberOf(root.workspace()) || root.Kind == "projects" && !x.visible(root.project) {
		fail(w, 404, "source resource not found")
		return true
	}
	if !root.sourceAllowed(x) {
		fail(w, 403, "you do not have permission to transfer this resource from the source workspace")
		return true
	}
	graph := a.transferGraph(root)
	options := a.transferOptions(root, graph)
	hash := sha256.New()
	for _, n := range graph {
		fmt.Fprintf(hash, "%s/%s/%s/%s/%s;", n.Kind, n.ID, n.service.VolumeID, n.volume.ProjectID, n.volume.ServiceID)
	}
	for _, option := range options {
		fmt.Fprintf(hash, "option/%s/%s/%s;", option.service.ID, option.service.service.VolumeID, option.volume.ID)
	}
	networks := a.networks(root.workspace())
	for _, network := range networks {
		fmt.Fprintf(hash, "network/%s/%s/%v;", network.ID, network.Name, network.Members)
	}
	planID := fmt.Sprintf("%x", hash.Sum(nil))
	if p[2] == "plan" {
		type dependency struct {
			transferPlanResource
			Allowed bool `json:"allowed"`
		}
		linked := []dependency{}
		for _, n := range graph[1:] {
			allowed := n.sourceAllowed(x)
			resource := n.transferResource
			if n.Kind == "projects" && !x.visible(n.project) {
				resource = transferResource{transferRef: transferRef{Kind: n.Kind}}
			}
			linked = append(linked, dependency{transferPlanResource{resource, n.service.VolumeID}, allowed})
		}
		type availableService struct {
			dependency
			Volume         *dependency `json:"volume,omitempty"`
			SharedNetworks []string    `json:"shared_networks,omitempty"`
		}
		available := []availableService{}
		rootEndpoint := Endpoint{strings.TrimSuffix(root.Kind, "s"), root.ID}
		for _, option := range options {
			s, v := option.service, option.volume
			item := availableService{dependency: dependency{
				transferPlanResource{s.transferResource, s.service.VolumeID}, s.sourceAllowed(x) && s.service.NodeID == "",
			}}
			if v.ID != "" {
				item.Volume = &dependency{transferPlanResource{transferResource: v.transferResource}, v.sourceAllowed(x) && v.volume.NodeID == ""}
			}
			for _, network := range networks {
				if slices.Contains(network.Members, rootEndpoint) && slices.Contains(network.Members, Endpoint{"service", s.ID}) {
					item.SharedNetworks = append(item.SharedNetworks, network.Name)
				}
			}
			available = append(available, item)
		}
		reply(w, 200, struct {
			SourceWorkspace string               `json:"source_workspace_id"`
			Root            transferPlanResource `json:"root"`
			Linked          []dependency         `json:"linked"`
			PlanID          string               `json:"plan_id"`
			Available       []availableService   `json:"available,omitempty"`
		}{root.workspace(), transferPlanResource{root.transferResource, root.service.VolumeID}, linked, planID, available})
		return true
	}
	if in.PlanID != "" && in.PlanID != planID {
		fail(w, 409, "resource links changed; reopen the transfer to review them")
		return true
	}
	checkVolumes := p[2] == "volume-check"
	var dst Record
	if !checkVolumes {
		dst, err = a.store.Get(in.Destination)
		if err != nil || dst.Kind != "workspaces" || !x.visible(dst) {
			fail(w, 404, "destination workspace not found")
			return true
		}
		if dst.ID == root.workspace() {
			fail(w, 400, "choose a different workspace")
			return true
		}
	}
	move := p[2] == "move"
	explicit := map[transferRef]bool{root.transferRef: true}
	optionalServices := map[string]bool{}
	if in.Include != nil {
		for _, ref := range *in.Include {
			explicit[ref] = true
		}
		for _, option := range options {
			if explicit[option.service.transferRef] {
				optionalServices[option.service.ID] = true
				graph = append(graph, option.service)
				if option.volume.ID != "" && !slices.ContainsFunc(graph, func(n transferNode) bool { return n.transferRef == option.volume.transferRef }) {
					graph = append(graph, option.volume)
				}
			}
		}
	}
	selected := []transferNode{}
	for _, n := range graph {
		if in.Include != nil && !explicit[n.transferRef] {
			continue
		}
		delete(explicit, n.transferRef)
		if n.Kind == "services" && n.service.NodeID != "" || n.Kind == "volumes" && n.volume.NodeID != "" {
			fail(w, 409, "agent services and volumes cannot be transferred between workspaces")
			return true
		}
		if !n.sourceAllowed(x) {
			fail(w, 403, "source workspace permissions do not allow transferring all selected "+n.Kind)
			return true
		}
		if !checkVolumes && !n.destinationAllowed(x, dst.ID) {
			fail(w, 403, "destination workspace permissions do not allow creating "+n.Kind)
			return true
		}
		selected = append(selected, n)
	}
	if len(explicit) != 0 {
		fail(w, 409, "resource links changed; review the transfer again")
		return true
	}
	if checkVolumes {
		reply(w, 200, struct {
			PlanID  string                `json:"plan_id"`
			Volumes []transferVolumeCheck `json:"volumes"`
		}{planID, a.checkTransferVolumes(x, root.workspace(), selected)})
		return true
	}
	locks := []*sync.Mutex{}
	defer func() {
		for _, lock := range locks {
			lock.Unlock()
		}
	}()
	for _, n := range graph {
		key := n.ID
		switch n.Kind {
		case "apps":
			key = "recipe:" + n.ID
		case "services":
		case "projects":
			for _, p := range append(a.previews(n.ID), n.project) {
				lock := &a.projectSleepState(p.ID).mu
				if !lock.TryLock() {
					fail(w, 409, "a selected project is busy; try again when it is idle")
					return true
				}
				locks = append(locks, lock)
			}
			continue
		default:
			continue
		}
		lock := serviceLock(key)
		if !lock.TryLock() {
			fail(w, 409, "a selected resource is busy; try again when it is idle")
			return true
		}
		locks = append(locks, lock)
	}
	a.certMu.Lock()
	defer a.certMu.Unlock()
	refresh := false
	defer func() {
		if refresh {
			a.refresh()
		}
	}()
	a.store.Lock()
	defer a.store.Unlock()
	for i, n := range graph {
		fresh, err := a.transferNode(n.transferRef)
		if err != nil || fresh.workspace() != root.workspace() {
			fail(w, 409, "resource changed; review the transfer again")
			return true
		}
		graph[i] = fresh
		for j := range selected {
			if selected[j].transferRef == fresh.transferRef {
				if !fresh.sourceAllowed(x) {
					fail(w, 403, "source workspace permissions do not allow transferring "+fresh.Kind)
					return true
				}
				selected[j] = fresh
				break
			}
		}
	}
	result, notes, err := a.transferResources(r.Context(), x, uid, root.workspace(), dst, graph, selected, networks, optionalServices, move, in.DetachRoutes)
	if err != nil {
		var conflict transferConflict
		if errors.As(err, &conflict) {
			fail(w, 409, conflict.Error())
		} else {
			fail(w, 500, "transfer failed: "+err.Error())
		}
		return true
	}
	refresh = move
	for _, ws := range []string{root.workspace(), dst.ID} {
		a.audit(r.Context(), uid, "workspace."+p[2], root.ID, scopeWorkspace, ws, map[string]string{"source": root.workspace(), "destination": dst.ID, "kind": root.Kind})
	}
	reply(w, 200, map[string]any{"resources": result, "notes": notes})
	return true
}

func (a *Server) checkTransferVolumes(x *access, ws string, selected []transferNode) []transferVolumeCheck {
	volumes := []transferVolumeCheck{}
	workloads := map[string]transferResource{}
	var composeContainers map[string]Record
	check := func(resource transferResource, key, dockerName, projectID string) {
		v := transferVolumeCheck{transferResource: resource, VolumeKey: key, Workloads: []transferResource{}}
		out, err := a.serviceDocker("ps", "-q", "--filter", "volume="+dockerName)
		switch {
		case err != nil:
			v.Status = "unknown"
		case strings.TrimSpace(out) == "":
			v.Status = "idle"
			if projectID != "" && a.projectTransferBusy(projectID) {
				v.Status = "busy"
				if p := a.visibleTransferProject(x, ws, projectID); p.ID != "" {
					v.Workloads = append(v.Workloads, p)
				} else {
					v.UnlistedWorkloads++
				}
			}
		default:
			v.Status = "busy"
			seen := map[transferRef]bool{}
			containers := map[string]bool{}
			for _, id := range strings.Fields(out) {
				if containers[id] {
					continue
				}
				containers[id] = true
				workload, checked := workloads[id]
				if !checked {
					workload = a.transferContainerWorkload(x, ws, id, &composeContainers)
					workloads[id] = workload
				}
				if workload.ID == "" {
					v.UnlistedWorkloads++
				} else if !seen[workload.transferRef] {
					seen[workload.transferRef] = true
					v.Workloads = append(v.Workloads, workload)
				}
			}
		}
		volumes = append(volumes, v)
	}
	for _, n := range selected {
		switch n.Kind {
		case "volumes":
			check(n.transferResource, "", volumeName(n.ID), n.volume.ProjectID)
		case "apps":
			for _, key := range n.app.Recipe.Volumes {
				resource := n.transferResource
				resource.Name += " (" + key + ")"
				check(resource, key, recipeVolume(n.ID, key), "")
			}
		}
	}
	return volumes
}

func (a *Server) visibleTransferProject(x *access, ws, id string) transferResource {
	if p, err := a.store.Get(id); err == nil && p.Kind == "projects" && projectWorkspace(p) == ws && x.visible(p) {
		return transferResource{transferRef{"projects", p.ID}, p.Name}
	}
	return transferResource{}
}

func (a *Server) transferContainerWorkload(x *access, ws, id string, composeContainers *map[string]Record) transferResource {
	const format = `[{{json .Id}},{{json (index .Config.Labels "startship.managed")}},{{json (index .Config.Labels "startship.service")}},{{json (index .Config.Labels "startship.recipe-app")}},{{json (index .Config.Labels "startship.app")}},{{json (index .Config.Labels "com.docker.compose.project")}}]`
	out, err := a.serviceDocker("container", "inspect", "--format", format, "--", id)
	var fields []string
	if err != nil || json.Unmarshal([]byte(out), &fields) != nil || len(fields) != 6 || !strings.HasPrefix(fields[0], id) {
		return transferResource{}
	}
	fullID, managed, service, recipeAppID, app, composeProject := fields[0], fields[1], fields[2], fields[3], fields[4], fields[5]
	switch {
	case managed == "true" && service != "":
		if s, err := getResource[Service](a, "services", service); err == nil && s.WorkspaceID == ws && s.NodeID == "" {
			return transferResource{transferRef{"services", s.ID}, s.Name}
		}
	case managed == "true" && recipeAppID != "":
		if app, err := getResource[recipeApp](a, "recipe_apps", recipeAppID); err == nil && app.WorkspaceID == ws {
			return transferResource{transferRef{"apps", app.ID}, app.Name}
		}
	case managed == "true" && app != "":
		if app, err := a.store.Get(app); err == nil && app.Kind == "apps" && x.visible(app) {
			return a.visibleTransferProject(x, ws, app.ProjectID)
		}
	case strings.HasPrefix(composeProject, "startship-env-"):
		if *composeContainers == nil {
			*composeContainers = map[string]Record{}
			for _, d := range a.store.List("deployments", "") {
				if d.BuildType == "compose" && d.Container != "" {
					(*composeContainers)[d.Container] = d
				}
			}
		}
		if d, ok := (*composeContainers)[fullID]; ok && x.visible(d) {
			return a.visibleTransferProject(x, ws, d.ProjectID)
		}
	}
	return transferResource{}
}

type transferConflict string

func (e transferConflict) Error() string { return string(e) }

type transferWrite struct {
	table  string
	record Record
	body   any
}

type transferVolume struct {
	from string
	to   string
}

type transferNetworkSplit struct {
	from, to Network
	members  []Endpoint
}

func (a *Server) transferNetworks(x *access, uid, source, destination string, networks []Network, ids map[transferRef]string, optionalServices map[string]bool, move bool) ([]transferWrite, []transferNetworkSplit, error) {
	var writes []transferWrite
	var splits []transferNetworkSplit
	var names map[string]bool
	for _, network := range networks {
		var remaining, original, selected []Endpoint
		hasOptionalService := false
		for _, member := range network.Members {
			if id := ids[transferRef{member.Kind + "s", member.ID}]; id != "" {
				original = append(original, member)
				selected = append(selected, Endpoint{member.Kind, id})
				hasOptionalService = hasOptionalService || member.Kind == "service" && optionalServices[member.ID]
			} else {
				remaining = append(remaining, member)
			}
		}
		if len(selected) == 0 {
			continue
		}
		preserve := hasOptionalService && len(selected) > 1
		if preserve {
			if !x.at(source, "")["networks.manage"] || !x.at(destination, "")["networks.manage"] {
				return nil, nil, transferConflict("preserving a shared network requires permission to manage networks in both workspaces")
			}
			if names == nil {
				names = map[string]bool{}
				for _, existing := range a.networks(destination) {
					names[existing.Name] = true
				}
			}
			if names[network.Name] {
				return nil, nil, transferConflict("a network named " + network.Name + " already exists in the destination")
			}
			names[network.Name] = true
			target := network
			target.WorkspaceID, target.Members = destination, selected
			if !move || len(remaining) > 0 {
				target.ID, target.Created, target.CreatedBy = randomID(), time.Now().UTC(), uid
			}
			writes = append(writes, transferWrite{"networks", Record{ID: target.ID, Kind: "networks", WorkspaceID: destination}, target})
			if move && len(remaining) == 0 {
				continue
			}
			if move {
				splits = append(splits, transferNetworkSplit{network, target, original})
			}
		}
		if move {
			network.Members = append([]Endpoint{}, remaining...)
			writes = append(writes, transferWrite{"networks", Record{ID: network.ID, Kind: "networks", WorkspaceID: source}, network})
		}
	}
	return writes, splits, nil
}

func (a *Server) stageTransferNetworkSplit(split transferNetworkSplit, undo *[]func()) error {
	from, to := workspaceNetwork(split.from.ID), workspaceNetwork(split.to.ID)
	*undo = append(*undo, func() {
		if _, err := a.serviceDocker("network", "inspect", to); err == nil {
			if _, err := a.serviceDocker("network", "rm", to); err != nil {
				log.Printf("transfer network rollback: %v", err)
			}
		}
	})
	for _, member := range split.members {
		_, name, ok := a.endpointInfo(member)
		if !ok {
			return transferConflict("a shared network member changed; review the transfer again")
		}
		host := endpointHost(member.Kind, name)
		oldJoin := netJoin{Network: from, Label: "startship.network=" + split.from.ID, Names: []string{host, host + ".local"}}
		newJoin := oldJoin
		newJoin.Network, newJoin.Label = to, "startship.network="+split.to.ID
		for _, w := range a.workloads(member) {
			out, err := a.serviceDocker("container", "inspect", "--format", "{{json .NetworkSettings.Networks}}", w.Container)
			if err != nil {
				if message := strings.ToLower(out); strings.Contains(message, "no such container") || strings.Contains(message, "no such object") {
					continue
				}
				return err
			}
			var attached map[string]json.RawMessage
			if err := json.Unmarshal([]byte(out), &attached); err != nil {
				return err
			}
			if err := a.joinWorkload(w, []netJoin{newJoin}); err != nil {
				return err
			}
			*undo = append(*undo, func() {
				if _, err := a.serviceDocker("network", "disconnect", "-f", to, w.Container); err != nil {
					log.Printf("transfer network rollback: %v", err)
				}
			})
			if _, ok := attached[from]; ok {
				if _, err := a.serviceDocker("network", "disconnect", "-f", from, w.Container); err != nil {
					return err
				}
				*undo = append(*undo, func() {
					if err := a.joinWorkload(w, []netJoin{oldJoin}); err != nil {
						log.Printf("transfer network rollback: %v", err)
					}
				})
			}
		}
	}
	return nil
}

func (a *Server) transferResources(ctx context.Context, x *access, uid, source string, dst Record, graph, selected []transferNode, networks []Network, optionalServices map[string]bool, move, detachRoutes bool) ([]transferResource, []string, error) {
	ids := map[transferRef]string{}
	for _, n := range selected {
		id := n.ID
		if !move {
			id = randomID()
		}
		ids[n.transferRef] = id
	}
	if !move {
		for _, n := range selected {
			if n.Kind == "services" && n.service.VolumeID != "" && ids[transferRef{"volumes", n.service.VolumeID}] == "" {
				return nil, nil, transferConflict("include service " + n.Name + "'s data volume to copy its data")
			}
		}
	}
	now := time.Now().UTC()
	records := []transferWrite{}
	volumes := []transferVolume{}
	result := []transferResource{}
	notes := []string{}
	detached := []Record{}
	removedRoutes := []Record{}
	if move {
		var err error
		records, detached, err = a.splitTransferLinks(x, graph, ids)
		if err != nil {
			return nil, nil, err
		}
		if len(detached) > 0 {
			notes = append(notes, "Unselected project connections were detached.")
		}
	}
	networkWrites, networkSplits, err := a.transferNetworks(x, uid, source, dst.ID, networks, ids, optionalServices, move)
	if err != nil {
		return nil, nil, err
	}
	records = append(records, networkWrites...)
	sourceStatus, err := a.statusConfig(source)
	if err != nil {
		return nil, nil, err
	}
	var removeStatus bool
	for _, n := range selected {
		id := ids[n.transferRef]
		result = append(result, transferResource{transferRef{n.Kind, id}, n.Name})
		record := Record{ID: id, Kind: n.Kind, WorkspaceID: dst.ID}
		switch n.Kind {
		case "projects":
			p := n.project
			p.ID, p.WorkspaceID, p.Parent, p.Owner = id, dst.ID, dst.ID, dst.Owner
			p.PreviewNamespace = ""
			if p.GitHub != nil {
				p.GitHub, p.GitURL, p.Branch, p.WebhookSecret = nil, "", "", ""
				notes = append(notes, "GitHub sources stay with their workspace integration; select a repository from a destination workspace integration.")
			}
			if move {
				child, removed, err := a.transferProjectChildren(x, p, source, detachRoutes)
				if err != nil {
					return nil, nil, err
				}
				records = append(records, child...)
				removedRoutes = append(removedRoutes, removed...)
				if slices.Contains(sourceStatus.Projects, id) {
					removeStatus = true
					sourceStatus.Projects = slices.DeleteFunc(sourceStatus.Projects, func(v string) bool { return v == id })
				}
			} else {
				p.Active, p.Sleeping, p.ResourcesUpdated, p.Created = "", false, nil, now
				if p.ProjectIcon != nil && p.ProjectIcon.Type == "favicon" {
					p.ProjectIcon = &store.ProjectIcon{Type: "favicon", Revision: randomID()}
				}
				if p.WebhookSecret != "" {
					p.WebhookSecret = randomID()
				}
				notes = append(notes, "Copied projects have no deployments or domains. Deploy them to start their containers.")
			}
			records = append(records, transferWrite{"records", p, p})
		case "services":
			s := n.service
			s.ID, s.WorkspaceID, s.Updated = id, dst.ID, now
			if !move {
				s.Status, s.Container, s.LastError = "stopped", "", ""
				s.Created, s.CreatedBy, s.ExternalPort = now, uid, 0
			} else {
				var targeted bool
				a.store.DB.QueryRow("SELECT EXISTS (SELECT 1 FROM backup_targets WHERE resource_id=? AND workspace_id=?)", s.ID, source).Scan(&targeted)
				if targeted {
					if err := a.forgetServiceBackups(source, s.ID); err != nil {
						return nil, nil, transferConflict(err.Error())
					}
					notes = append(notes, "Backup policies and existing backups stay in the source workspace; set a policy in the destination workspace.")
				}
			}
			s.VolumeID = ids[transferRef{"volumes", s.VolumeID}]
			if err := a.validateService(s); err != nil {
				return nil, nil, transferConflict("service " + s.Name + ": " + err.Error())
			}
			records = append(records, transferWrite{"services", record, s})
			if !move {
				notes = append(notes, "Copied services are stopped and have no published ports.")
			}
		case "volumes":
			v := n.volume
			if v.Purpose != "" {
				return nil, nil, transferConflict("confirm or roll back the restore that uses this volume first")
			}
			v.ID, v.WorkspaceID = id, dst.ID
			v.ProjectID, v.ServiceID = ids[transferRef{"projects", v.ProjectID}], ids[transferRef{"services", v.ServiceID}]
			if v.ProjectID == "" {
				v.MountPath = ""
			}
			if !move {
				v.Created, v.CreatedBy = now, uid
				volumes = append(volumes, transferVolume{volumeName(n.ID), volumeName(id)})
			}
			records = append(records, transferWrite{"volumes", record, v})
		case "apps":
			app := n.app
			if app.Action != "" {
				return nil, nil, transferConflict("wait for app " + app.Name + " to finish its current action")
			}
			for _, other := range listResources[recipeApp](a, "recipe_apps", dst.ID) {
				if other.Name == app.Name {
					return nil, nil, transferConflict("an app named " + app.Name + " already exists in the destination")
				}
			}
			app.ID, app.WorkspaceID = id, dst.ID
			if move {
				if len(app.Domains) != 0 {
					if !detachRoutes || !x.at(source, "")["workspace.domains"] {
						return nil, nil, transferConflict("disconnect application routes before moving, or explicitly detach them with workspace domain permission")
					}
					app.Domains = []recipeDomain{}
					notes = append(notes, "Application routes were detached.")
				}
			} else {
				app.Running, app.Status, app.Error, app.Created = false, "stopped", "", now
				app.Domains, app.Containers = []recipeDomain{}, map[string]appStatus{}
				for port := range app.Ports {
					app.Ports[port] = 0
				}
				for _, vol := range app.Recipe.Volumes {
					volumes = append(volumes, transferVolume{recipeVolume(n.ID, vol), recipeVolume(id, vol)})
				}
				notes = append(notes, "Copied apps are stopped and have no domains or published ports.")
			}
			record.Kind = "recipe_apps"
			records = append(records, transferWrite{"recipe_apps", record, app})
		}
	}
	for _, c := range a.connections(source) {
		from, to := ids[transferRef{c.From.Kind + "s", c.From.ID}], ids[transferRef{c.To.Kind + "s", c.To.ID}]
		if from == "" || to == "" {
			continue
		}
		if !move {
			c.ID, c.Created, c.CreatedBy = randomID(), now, uid
		}
		c.WorkspaceID, c.From.ID, c.To.ID = dst.ID, from, to
		records = append(records, transferWrite{"connections", Record{ID: c.ID, Kind: "connections", WorkspaceID: dst.ID}, c})
	}
	created := []string{}
	var undoNetwork []func()
	committed := false
	defer func() {
		if !committed {
			for i := len(undoNetwork) - 1; i >= 0; i-- {
				undoNetwork[i]()
			}
			for _, name := range created {
				a.serviceDocker("volume", "rm", name)
			}
		}
	}()
	for _, v := range volumes {
		if v.from != "" {
			for _, n := range graph {
				if n.Kind == "projects" && a.projectTransferBusy(n.ID) {
					return nil, nil, transferConflict("wait for project deployments to finish before copying volumes")
				}
			}
			out, err := a.serviceDocker("ps", "-q", "--filter", "volume="+v.from)
			if err != nil {
				return nil, nil, err
			}
			if strings.TrimSpace(out) != "" {
				return nil, nil, transferConflict("stop workloads using the selected volumes before copying them")
			}
			if _, err = a.serviceDocker("volume", "inspect", v.from); err != nil {
				return nil, nil, err
			}
		}
		if _, err := a.serviceDocker("volume", "create", v.to); err != nil {
			return nil, nil, err
		}
		created = append(created, v.to)
		if v.from != "" {
			err := a.backupStream(ctx, nil, "run", "--rm", "--network", "none", "-v", v.from+":/source:ro", "-v", v.to+":/target", backupImage(), "sh", "-ec", "cp -a /source/. /target/")
			if err != nil {
				return nil, nil, err
			}
		}
	}
	for _, split := range networkSplits {
		if err := a.stageTransferNetworkSplit(split, &undoNetwork); err != nil {
			return nil, nil, err
		}
	}
	if err := a.writeTransfer(ctx, uid, records, removedRoutes, source, sourceStatus.Projects, removeStatus, move); err != nil {
		return nil, nil, err
	}
	committed = true
	if removeStatus {
		a.live.publish(liveEvent{changeKey: "status_page:" + source})
	}
	for _, row := range records {
		if move && row.record.WorkspaceID == dst.ID {
			old := row.record
			old.WorkspaceID = source
			a.live.publish(liveEvent{changeKey: "transfer:" + source + ":" + old.ID, record: old})
		}
		a.store.Notify(row.record)
	}
	a.store.Notify(detached...)
	if len(removedRoutes) > 0 {
		notes = append(notes, "Project routes were detached.")
		for _, route := range removedRoutes {
			if a.store.OnChange != nil {
				a.store.OnChange(route, true)
			}
		}
	}
	if move {
		a.publishDomains(source)
		a.publishDomains(dst.ID)
	}
	slices.Sort(notes)
	return result, slices.Compact(notes), nil
}

func (a *Server) splitTransferLinks(x *access, graph []transferNode, ids map[transferRef]string) ([]transferWrite, []Record, error) {
	writes := []transferWrite{}
	projects := []Record{}
	projectLink := func(n transferNode, moving bool, project string) (bool, error) {
		if project == "" || moving == (ids[transferRef{"projects", project}] != "") {
			return false, nil
		}
		p := x.project(project)
		if p.ID == "" || !x.can(p, "project.settings") || !x.at(n.workspace(), "")["services.manage"] {
			return false, transferConflict("disconnecting an omitted resource requires managing both ends of the connection")
		}
		if p.Active != "" || len(a.previews(p.ID)) > 0 || n.Kind == "services" && n.service.Container != "" {
			return false, transferConflict("include connected workloads in the move, or disconnect them and remove their existing deployments first")
		}
		for _, kind := range []string{"apps", "releases", "deployments"} {
			for _, r := range a.store.List(kind, p.Owner) {
				if r.ProjectID == p.ID && (r.Active != "" || slices.Contains([]string{"queued", "building", "testing", "pre_deploy", "release", "starting", "activating", "running", "unknown"}, r.Status)) {
					return false, transferConflict("include connected workloads in the move while they have deployments")
				}
			}
		}
		projects = append(projects, p)
		return true, nil
	}
	if len(graph) > 0 {
		ws := graph[0].workspace()
		for _, c := range a.connections(ws) {
			if (ids[transferRef{c.From.Kind + "s", c.From.ID}] != "") != (ids[transferRef{c.To.Kind + "s", c.To.ID}] != "") {
				return nil, nil, transferConflict("move connected resources together, or remove the connection " + c.Alias + " first")
			}
		}
		for _, b := range a.transferBindings(ws) {
			if (ids[transferRef{"projects", b.project}] != "") != (ids[transferRef{"services", b.service}] != "") {
				return nil, nil, transferConflict("move bound services together, or remove the service binding " + b.alias + " first")
			}
		}
	}
	for _, n := range graph {
		moving := ids[n.transferRef] != ""
		row := Record{ID: n.ID, Kind: n.Kind, WorkspaceID: n.workspace()}
		switch n.Kind {
		case "services":
			s := n.service
			if s.VolumeID != "" && moving != (ids[transferRef{"volumes", s.VolumeID}] != "") {
				return nil, nil, transferConflict("move a service and its data volume together")
			}
		case "volumes":
			v := n.volume
			if v.ServiceID != "" && moving != (ids[transferRef{"services", v.ServiceID}] != "") {
				return nil, nil, transferConflict("move a service and its data volume together")
			}
			detach, err := projectLink(n, moving, v.ProjectID)
			if err != nil {
				return nil, nil, err
			}
			if !moving && detach {
				v.ProjectID, v.MountPath = "", ""
				writes = append(writes, transferWrite{"volumes", row, v})
			}
		}
	}
	return writes, projects, nil
}

func (a *Server) transferProjectChildren(x *access, p Record, source string, detachRoutes bool) ([]transferWrite, []Record, error) {
	if len(a.assignments("a.scope=? AND a.scope_id=?", scopeProject, p.ID))+len(a.overrides(scopeProject, p.ID)) > 0 &&
		(!x.at(source, "")["members.manage"] || !x.at(p.WorkspaceID, "")["members.manage"]) {
		return nil, nil, transferConflict("moving a project with its own access rules requires permission to manage members in both workspaces")
	}
	out := []transferWrite{}
	removed := []Record{}
	if a.projectTransferBusy(p.ID) {
		return nil, nil, transferConflict("wait for project deployments to finish")
	}
	for _, kind := range []string{"apps", "routes", "releases", "deployments", "previews"} {
		for _, child := range a.store.List(kind, "") {
			if child.ProjectID != p.ID {
				continue
			}
			if kind == "routes" {
				if !detachRoutes || !x.at(source, p.ID)["domains.manage"] {
					return nil, nil, transferConflict("hostname ownership stays in the source workspace; disconnect routes before moving, or explicitly detach them with route management permission")
				}
				removed = append(removed, child)
				continue
			}
			child.Owner = p.Owner
			if child.WorkspaceID != "" {
				child.WorkspaceID = p.WorkspaceID
			}
			out = append(out, transferWrite{"records", child, child})
		}
	}
	return out, removed, nil
}

func (a *Server) projectTransferBusy(id string) bool {
	var locked bool
	if err := a.store.DB.QueryRow(`SELECT EXISTS(SELECT 1 FROM execution_locks l JOIN environments e ON e.id=l.resource_id
		WHERE l.resource_kind='environment' AND e.project_id=?) OR EXISTS (
		SELECT 1 FROM workload_placements p JOIN environment_deployments d ON d.id=p.target_id
		WHERE p.target_kind='deployment' AND p.state!='released' AND d.project_id=?)`, id, id).Scan(&locked); err != nil || locked {
		return true
	}
	for _, kind := range []string{"releases", "deployments"} {
		for _, child := range a.store.List(kind, "") {
			if child.ProjectID == id && (slices.Contains([]string{"queued", "building", "testing", "pre_deploy", "release", "starting", "activating", "unknown"}, child.Status) ||
				kind == "releases" && child.Status == "ready") {
				return true
			}
		}
	}
	return false
}

func (a *Server) writeTransfer(ctx context.Context, uid string, records []transferWrite, removedRoutes []Record, source string, statusProjects []string, removeStatus, move bool) error {
	tx, err := a.store.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Moving a project cascades its environments to the destination before their
	// service bindings follow, so check foreign keys once the whole move is written.
	if _, err := tx.Exec("SET CONSTRAINTS ALL DEFERRED"); err != nil {
		return err
	}
	for _, route := range removedRoutes {
		if _, err := tx.Exec("DELETE FROM records WHERE id=? AND kind='routes'", route.ID); err != nil {
			return err
		}
		var claimed bool
		if err := tx.QueryRow("SELECT EXISTS (SELECT 1 FROM host_claims WHERE host=?)", route.Host).Scan(&claimed); err != nil {
			return err
		}
		if !claimed {
			scope := activityScope{kind: scopeProject, id: route.ProjectID, workspace: source}
			if err := writeAudit(tx, requestSession(ctx), uid, "route.release", route.Host, "system", scope, nil); err != nil {
				return err
			}
		}
	}
	for _, row := range records {
		body, err := json.Marshal(row.body)
		if err != nil {
			return err
		}
		r := row.record
		if move && row.table == "records" && r.Kind == "projects" {
			var groupDeployment bool
			if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM deployment_env_group_values v
				JOIN environment_deployments d ON d.id=v.deployment_id WHERE d.project_id=?
				AND d.state NOT IN ('failed','cancelled','superseded'))`, r.ID).Scan(&groupDeployment); err != nil {
				return err
			}
			if groupDeployment {
				return transferConflict("deploy without workspace env group values before moving this project")
			}
			if _, err := tx.Exec("DELETE FROM domain_grants WHERE project_id=? AND workspace_id=?", r.ID, source); err != nil {
				return err
			}
		}
		if move && row.table == "recipe_apps" {
			if _, err := tx.Exec("DELETE FROM host_claims WHERE target_kind='recipe_app' AND target_id=? AND workspace_id=?", r.ID, source); err != nil {
				return err
			}
		}
		if row.table == "records" && r.Kind == "projects" {
			if _, err := tx.Exec("DELETE FROM project_sources WHERE project_id=?", r.ID); err != nil {
				return err
			}
		}
		if row.table == "records" {
			_, err = tx.Exec("INSERT INTO records VALUES(?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET owner=excluded.owner,parent=excluded.parent,body=excluded.body", r.ID, r.Kind, r.Owner, r.Parent, string(body))
		} else if row.table == "certificates" {
			_, err = tx.Exec("UPDATE certificates SET workspace_id=?,body=? WHERE id=?", r.WorkspaceID, string(body), r.ID)
		} else {
			_, err = tx.Exec("INSERT INTO "+row.table+" VALUES(?,?,?) ON CONFLICT(id) DO UPDATE SET workspace_id=excluded.workspace_id,body=excluded.body", r.ID, r.WorkspaceID, string(body))
		}
		if err != nil {
			return fmt.Errorf("save %s: %w", row.table, err)
		}
		if row.table == "records" && r.Kind == "projects" {
			if err := store.SaveProjectSource(tx, r); err != nil {
				return fmt.Errorf("save project source: %w", err)
			}
			if move {
				if _, err := tx.Exec("UPDATE environment_service_bindings SET workspace_id=? WHERE environment_id IN (SELECT id FROM environments WHERE project_id=?)", r.Parent, r.ID); err != nil {
					return err
				}
			} else if err := store.CreateProductionEnvironment(tx, r); err != nil {
				return err
			}
		}
	}
	if removeStatus {
		body, _ := json.Marshal(statusProjects)
		if _, err := tx.Exec("UPDATE status_pages SET projects=? WHERE workspace_id=?", string(body), source); err != nil {
			return err
		}
	}
	return tx.Commit()
}
