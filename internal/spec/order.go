package spec

import (
	"fmt"
	"sort"
	"strings"
)

// Node is one schedulable unit of an apply: a service or a task.
type Node struct {
	Task bool
	Name string
}

// OrderedNodes returns services and tasks in dependency order. Tasks come
// first (in declaration order) and pull in whatever they depend on; then the
// services, in declaration order. A task with no dependencies therefore runs
// before any service is deployed.
func (sp *Spec) OrderedNodes() ([]Node, error) {
	services := map[string]Service{}
	tasks := map[string]Task{}
	for _, s := range sp.Services {
		services[s.Name] = s
	}
	for _, t := range sp.Tasks {
		tasks[t.Name] = t
	}
	var out []Node
	state := map[string]int{} // 1 = visiting, 2 = done
	var visit func(name string, path []string) error
	visit = func(name string, path []string) error {
		switch state[name] {
		case 2:
			return nil
		case 1:
			return fmt.Errorf("dependency cycle: %s -> %s", strings.Join(path, " -> "), name)
		}
		state[name] = 1
		var deps []string
		n := Node{Name: name}
		if t, ok := tasks[name]; ok {
			n.Task = true
			deps = t.Deps()
		} else {
			deps = append(deps, services[name].After...)
			sort.Strings(deps)
		}
		for _, d := range deps {
			if err := visit(d, append(path, name)); err != nil {
				return err
			}
		}
		state[name] = 2
		out = append(out, n)
		return nil
	}
	for _, t := range sp.Tasks {
		if err := visit(t.Name, nil); err != nil {
			return nil, err
		}
	}
	for _, s := range sp.Services {
		if err := visit(s.Name, nil); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Ordered returns the services in dependency order (After first), stable otherwise.
func (sp *Spec) Ordered() ([]Service, error) {
	nodes, err := sp.OrderedNodes()
	if err != nil {
		return nil, err
	}
	byName := map[string]Service{}
	for _, s := range sp.Services {
		byName[s.Name] = s
	}
	var out []Service
	for _, n := range nodes {
		if !n.Task {
			out = append(out, byName[n.Name])
		}
	}
	return out, nil
}
