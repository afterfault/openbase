// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package verify

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
)

// Limits on how far one check file fans out.
const (
	maxViewports = 10
	maxMatrix    = 50
	// MaxCells caps the cells (check x viewport x matrix entry) of one run.
	MaxCells   = 500
	maxVarSize = 2000
)

var (
	varName     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)
	placeholder = regexp.MustCompile(`\{\{\s*([A-Za-z_][A-Za-z0-9_]{0,63})\s*\}\}`)
	objectID    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)
	attrName    = regexp.MustCompile(`^[^\s"'>/=\x00-\x1f]{1,128}$`)
	httpMethod  = regexp.MustCompile(`^[A-Za-z]{3,16}$`)
)

func validViewport(v Viewport) error {
	if v.Width < 200 || v.Width > 3840 || v.Height < 200 || v.Height > 2160 {
		return errors.New("must be between 200x200 and 3840x2160")
	}
	if v.Name != "" && !shotName.MatchString(v.Name) {
		return fmt.Errorf("name %q must be lower-case letters, digits and dashes", v.Name)
	}
	return nil
}

// validateSetup checks the parts of a check that shape its sessions:
// viewports, context, storage state, resource map and matrix.
func (c *Check) validateSetup() error {
	if c.Viewport != nil {
		if err := validViewport(*c.Viewport); err != nil {
			return fmt.Errorf("check file: viewport %w", err)
		}
	}
	if c.Viewport != nil && len(c.Viewports) > 0 {
		return errors.New("check file: give viewport or viewports, not both")
	}
	if len(c.Viewports) > maxViewports {
		return fmt.Errorf("check file: more than %d viewports", maxViewports)
	}
	seen := map[string]bool{}
	for i, v := range c.Viewports {
		if err := validViewport(v); err != nil {
			return fmt.Errorf("check file: viewports[%d] %w", i, err)
		}
		if seen[v.label()] {
			return fmt.Errorf("check file: viewport %q is listed twice; give each a name", v.label())
		}
		seen[v.label()] = true
	}
	if c.Context != nil && !objectID.MatchString(c.Context.ID) {
		return errors.New("check file: context.id must be a context id")
	}
	if c.StorageState != "" {
		p := c.StorageState
		if strings.ContainsRune(p, 0) || strings.HasPrefix(p, "/") || strings.Contains(p, "\\") {
			return errors.New("check file: storageState must be a path relative to the check file")
		}
	}
	if m := c.ResourceMap; m != nil {
		switch m.mode() {
		case "strict", "passthrough":
			if !objectID.MatchString(m.ID) {
				return fmt.Errorf("check file: resourceMap.id is required in %s mode", m.mode())
			}
		case "record":
			if m.ID != "" {
				return errors.New("check file: resourceMap in record mode takes no id; it makes a new map")
			}
		default:
			return errors.New("check file: resourceMap.mode must be strict, passthrough or record")
		}
	}
	if len(c.Matrix) > maxMatrix {
		return fmt.Errorf("check file: more than %d matrix entries", maxMatrix)
	}
	used := c.placeholders()
	names := map[string]bool{}
	for i, e := range c.Matrix {
		where := fmt.Sprintf("check file: matrix[%d]", i)
		if !shotName.MatchString(e.Name) {
			return fmt.Errorf("%s: name %q must be lower-case letters, digits and dashes", where, e.Name)
		}
		if names[e.Name] {
			return fmt.Errorf("%s: name %q is used twice", where, e.Name)
		}
		names[e.Name] = true
		for _, k := range slices.Sorted(maps.Keys(e.Vars)) {
			if !varName.MatchString(k) {
				return fmt.Errorf("%s: %q is not a variable name", where, k)
			}
			if len(e.Vars[k]) > maxVarSize {
				return fmt.Errorf("%s: %s is over %d bytes", where, k, maxVarSize)
			}
		}
		for _, k := range used {
			if _, ok := e.Vars[k]; !ok {
				return fmt.Errorf("%s (%s) has no value for {{%s}}", where, e.Name, k)
			}
		}
	}
	if len(c.Matrix) == 0 && len(used) > 0 {
		return fmt.Errorf("check file: {{%s}} is a placeholder, but there is no matrix to fill it", used[0])
	}
	if n := c.cellCount(); n > MaxCells {
		return fmt.Errorf("check file: %d viewports x %d matrix entries is over %d runs", max(len(c.Viewports), 1), max(len(c.Matrix), 1), MaxCells)
	}
	return nil
}

func (c *Check) cellCount() int { return max(len(c.Viewports), 1) * max(len(c.Matrix), 1) }

// Runs is how many sessions the check runs: one per viewport and matrix
// entry.
func (c *Check) Runs() int { return c.cellCount() }

// validate checks one expect step's combination of fields.
func (e *Expect) validate() error {
	switch {
	case e.Request != nil:
		r := e.Request
		if e.Selector != "" || e.Text != "" || e.Absent || e.Count != nil || e.Attribute != nil || e.Role != "" || e.Name != "" {
			return errors.New("expect.request stands alone: no selector, text, absent, count, attribute or role")
		}
		if r.URL == "" {
			return errors.New("expect.request needs a url")
		}
		if r.Method != "" && !httpMethod.MatchString(r.Method) {
			return fmt.Errorf("expect.request.method %q is not an HTTP method", r.Method)
		}
		if r.Status != 0 && (r.Status < 100 || r.Status > 599) {
			return errors.New("expect.request.status must be an HTTP status (100-599)")
		}
		if j := r.JSON; j != nil {
			if j.Path == "" || len(j.Path) > 256 || slices.Contains(strings.Split(j.Path, "."), "") {
				return errors.New("expect.request.json.path must be dotted keys such as user.name or items.0.id")
			}
			if len(j.Equals) == 0 {
				return errors.New("expect.request.json needs equals")
			}
		}
	case e.Role != "":
		if e.Selector != "" || e.Text != "" || e.Count != nil || e.Attribute != nil {
			return errors.New("expect.role goes with name (and absent) only")
		}
		if !attrName.MatchString(e.Role) {
			return fmt.Errorf("expect.role %q is not an ARIA role", e.Role)
		}
	case e.Name != "":
		return errors.New("expect.name is the accessible name of a role; give role too")
	case e.Count != nil:
		if e.Selector == "" || e.Text != "" || e.Absent || e.Attribute != nil {
			return errors.New("expect.count needs a selector, and no text, absent or attribute")
		}
		if *e.Count < 0 || *e.Count > 10000 {
			return errors.New("expect.count must be between 0 and 10000")
		}
	case e.Attribute != nil:
		if e.Selector == "" || e.Text != "" {
			return errors.New("expect.attribute needs a selector, and no text")
		}
		if !attrName.MatchString(e.Attribute.Name) {
			return fmt.Errorf("expect.attribute.name %q is not an attribute name", e.Attribute.Name)
		}
	default:
		if e.Selector == "" && e.Text == "" {
			return errors.New("expect needs a selector, text or both")
		}
	}
	return nil
}

// fields calls f with every string of the check a matrix may fill.
func (c *Check) fields(f func(*string)) {
	f(&c.URL)
	for i := range c.Steps {
		s := &c.Steps[i]
		for _, p := range []*string{&s.Claim, &s.Name, &s.Goto, &s.Click} {
			f(p)
		}
		if s.Fill != nil {
			f(&s.Fill.Selector)
			if s.Fill.Value != nil {
				f(s.Fill.Value)
			}
		}
		if e := s.Expect; e != nil {
			for _, p := range []*string{&e.Selector, &e.Text, &e.Role, &e.Name} {
				f(p)
			}
			if e.Attribute != nil && e.Attribute.Value != nil {
				f(e.Attribute.Value)
			}
			if r := e.Request; r != nil {
				f(&r.URL)
				if r.JSON != nil {
					f(&r.JSON.Path)
					// Values go into equals as they are: "{{name}}" is a
					// JSON string once filled.
					eq := string(r.JSON.Equals)
					f(&eq)
					r.JSON.Equals = json.RawMessage(eq)
				}
			}
		}
	}
}

// placeholders lists the {{names}} the check uses, sorted.
func (c *Check) placeholders() []string {
	set := map[string]bool{}
	c.fields(func(p *string) {
		for _, m := range placeholder.FindAllStringSubmatch(*p, -1) {
			set[m[1]] = true
		}
	})
	return slices.Sorted(maps.Keys(set))
}

// copyCheck is a deep copy of c.
func copyCheck(c *Check) (*Check, error) {
	b, err := json.Marshal(c)
	if err != nil {
		return nil, err
	}
	var out Check
	if err = json.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// fill is c with an entry's vars put in for its placeholders.
func (c *Check) fill(e MatrixEntry) (*Check, error) {
	out, err := copyCheck(c)
	if err != nil {
		return nil, err
	}
	out.fields(func(p *string) {
		*p = placeholder.ReplaceAllStringFunc(*p, func(m string) string {
			return e.Vars[placeholder.FindStringSubmatch(m)[1]]
		})
	})
	return out, nil
}

// cell is one session's run: a check, at one viewport, with one matrix
// entry's values.
type cell struct {
	// name is the cell's folder under cells/ ("" for a run of one cell,
	// which keeps the flat proof layout).
	name     string
	input    CheckInput
	check    *Check
	viewport Viewport
	matrix   string
	vars     map[string]string
}

// expand turns the run's checks into cells, named check-viewport-entry
// (only the parts that vary).
func expand(inputs []CheckInput) ([]*cell, error) {
	var cells []*cell
	slugs := map[string]int{}
	for _, in := range inputs {
		c := in.Check
		slug := checkSlug(in)
		slugs[slug]++
		if n := slugs[slug]; n > 1 {
			slug = fmt.Sprintf("%s-%d", slug, n)
		}
		vps := c.Viewports
		if len(vps) == 0 {
			v := Viewport{Width: 1280, Height: 800}
			if c.Viewport != nil {
				v = *c.Viewport
			}
			vps = []Viewport{v}
		}
		entries := c.Matrix
		if len(entries) == 0 {
			entries = []MatrixEntry{{}}
		}
		for _, v := range vps {
			for _, e := range entries {
				cc := c
				if e.Name != "" {
					var err error
					if cc, err = c.fill(e); err != nil {
						return nil, err
					}
				}
				var parts []string
				if len(inputs) > 1 {
					parts = append(parts, slug)
				}
				if len(c.Viewports) > 0 {
					parts = append(parts, v.label())
				}
				if e.Name != "" {
					parts = append(parts, e.Name)
				}
				in := in
				if in.Target == "" {
					in.Target = cc.URL
				}
				cells = append(cells, &cell{name: strings.Join(parts, "-"), input: in, check: cc, viewport: v, matrix: e.Name, vars: e.Vars})
			}
		}
	}
	if len(cells) > MaxCells {
		return nil, fmt.Errorf("the run has %d cells (checks x viewports x matrix entries); the limit is %d", len(cells), MaxCells)
	}
	names := map[string]bool{}
	for _, c := range cells {
		if names[c.name] {
			return nil, fmt.Errorf("two runs are both named %q; name the viewports or matrix entries apart", c.name)
		}
		names[c.name] = true
	}
	return cells, nil
}

var slugBad = regexp.MustCompile(`[^a-z0-9]+`)

// checkSlug names a check's cells after its file (or its name).
func checkSlug(in CheckInput) string {
	base := path.Base(strings.ReplaceAll(in.Path, "\\", "/"))
	if in.Path == "" || base == "." || base == "/" {
		base = in.Check.Name
	}
	base = strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(base, ".yaml"), ".yml"), ".json")
	s := strings.Trim(slugBad.ReplaceAllString(strings.ToLower(base), "-"), "-")
	if len(s) > 40 {
		s = strings.Trim(s[:40], "-")
	}
	if s == "" {
		s = "check"
	}
	return s
}
