package render

import (
	"fmt"
	"html/template"
	"slices"
	"strings"

	"github.com/dwwescalelol/awf-cli/internal/awf"
)

// Graph geometry, in SVG user units.
const (
	nodeH     = 38
	minNodeW  = 128
	charW     = 7.8
	gapX      = 24
	gapY      = 64
	pad       = 20
	startGap  = 34
	laneGap   = 22
	labelChar = 7.0
	corner    = 8
	loopR     = 10
	loopLead  = 10
	loopInset = 24
	badgeW    = 15
)

func badges(t *awf.Task) int {
	n := 0
	if len(t.Uses) > 0 {
		n++
	}
	if len(t.Made()) > 0 {
		n++
	}
	return n
}

type node struct {
	id        string
	state     *awf.State
	rank, pos int
	pre       int
	x, y, w   float64
	unreached bool
}

func (n *node) cx() float64     { return n.x + n.w/2 }
func (n *node) bottom() float64 { return n.y + nodeH }
func (n *node) midY() float64   { return n.y + nodeH/2 }
func (n *node) right() float64  { return n.x + n.w }

type arc struct {
	from, to *node
	edge     awf.Edge
	back     bool
}

// layered places states in ranks by longest path from the start, with back
// edges removed, so the flow reads top to bottom. Edges between adjacent ranks
// run straight down; every other edge routes through a lane on the right.
type layered struct {
	nodes []*node
	byKey map[*awf.State]*node
	arcs  []arc
	ranks [][]*node
}

func layout(w *awf.Workflow) *layered {
	l := &layered{byKey: make(map[*awf.State]*node, len(w.States))}
	for _, s := range w.States {
		n := &node{id: fmt.Sprintf("t%d", len(l.nodes)), state: s, pre: -1, w: max(minNodeW, float64(len(s.Task.Name))*charW+32+float64(badges(s.Task))*badgeW)}
		l.nodes = append(l.nodes, n)
		l.byKey[s] = n
	}

	unreachable := make(map[*awf.State]bool)
	for _, s := range w.Unreachable() {
		unreachable[s] = true
	}

	// Depth-first from the start, then from any state it never entered, marks
	// back edges and yields a topological order of the rest.
	var order []*node
	onStack := make(map[*node]bool)
	counter := 0
	var visit func(n *node)
	visit = func(n *node) {
		n.pre = counter
		counter++
		onStack[n] = true
		for _, e := range n.state.Out {
			to := l.byKey[e.To]
			back := onStack[to]
			l.arcs = append(l.arcs, arc{from: n, to: to, edge: e, back: back})
			if to.pre < 0 {
				visit(to)
			}
		}
		onStack[n] = false
		order = append(order, n)
	}
	if w.Start != nil {
		visit(l.byKey[w.Start])
	}
	for _, n := range l.nodes {
		if n.pre < 0 {
			visit(n)
		}
		n.unreached = unreachable[n.state]
	}
	slices.Reverse(order)

	for _, n := range order {
		for _, a := range l.arcs {
			if a.from == n && !a.back {
				a.to.rank = max(a.to.rank, n.rank+1)
			}
		}
	}

	depth := 0
	for _, n := range l.nodes {
		depth = max(depth, n.rank+1)
	}
	l.ranks = make([][]*node, depth)
	for _, n := range l.nodes {
		l.ranks[n.rank] = append(l.ranks[n.rank], n)
	}
	for r, rank := range l.ranks {
		l.orderRank(r, rank)
	}
	l.place()
	return l
}

// orderRank sorts a rank by the mean position of its parents in the rank
// above, which keeps forward edges from crossing where it can.
func (l *layered) orderRank(r int, rank []*node) {
	weight := make(map[*node]float64, len(rank))
	for _, n := range rank {
		var sum, count float64
		for _, a := range l.arcs {
			if a.to == n && !a.back && a.from.rank == r-1 {
				sum += float64(a.from.pos)
				count++
			}
		}
		weight[n] = float64(n.pre)
		if count > 0 {
			weight[n] = sum/count*1000 + float64(n.pre)
		}
	}
	slices.SortStableFunc(rank, func(a, b *node) int {
		return compareFloat(weight[a], weight[b])
	})
	for i, n := range rank {
		n.pos = i
	}
}

func compareFloat(a, b float64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func (l *layered) place() {
	widths := make([]float64, len(l.ranks))
	core := 0.0
	for r, rank := range l.ranks {
		for i, n := range rank {
			if i > 0 {
				widths[r] += gapX
			}
			widths[r] += n.w
		}
		core = max(core, widths[r])
	}
	for r, rank := range l.ranks {
		x := pad + (core-widths[r])/2
		for _, n := range rank {
			n.x = x
			n.y = pad + startGap + float64(r)*(nodeH+gapY)
			x += n.w + gapX
		}
	}
}

// lanes assigns each routed arc a vertical lane right of the nodes. Arcs whose
// vertical spans do not overlap share a lane; shorter spans sit closer in.
func (l *layered) lanes(routed []int) map[int]int {
	slices.SortStableFunc(routed, func(a, b int) int {
		return compareFloat(l.span(a), l.span(b))
	})
	var taken [][][2]float64
	out := make(map[int]int, len(routed))
	for _, i := range routed {
		lo, hi := l.bounds(i)
		lane := 0
		for ; lane < len(taken); lane++ {
			free := true
			for _, iv := range taken[lane] {
				if lo <= iv[1]+nodeH/2 && iv[0] <= hi+nodeH/2 {
					free = false
					break
				}
			}
			if free {
				break
			}
		}
		if lane == len(taken) {
			taken = append(taken, nil)
		}
		taken[lane] = append(taken[lane], [2]float64{lo, hi})
		out[i] = lane
	}
	return out
}

func (l *layered) bounds(i int) (float64, float64) {
	a, b := l.arcs[i].from.midY(), l.arcs[i].to.midY()
	return min(a, b), max(a, b)
}

func (l *layered) span(i int) float64 {
	lo, hi := l.bounds(i)
	return hi - lo
}

// SVG draws the workflow's state machine. The start is marked by an entry
// arrow and each terminal state by a double outline, as in an automaton
// diagram. Each node links to its task's section of the page.
func SVG(w *awf.Workflow) (template.HTML, error) { return draw(w, false) }

func FullSVG(w *awf.Workflow) (template.HTML, error) { return draw(w, true) }

func draw(w *awf.Workflow, full bool) (template.HTML, error) {
	l := layout(w)

	right := 0.0
	bottom := 0.0
	for _, n := range l.nodes {
		right = max(right, n.right())
		bottom = max(bottom, n.bottom())
	}

	// Self-loops draw locally. Other edges that skip or climb ranks route
	// through lanes: on the left when both ends are leftmost in their ranks,
	// otherwise on the right, so they pass no node on the way.
	var leftRouted, rightRouted []int
	for i, a := range l.arcs {
		switch {
		case a.from == a.to, !a.back && a.to.rank == a.from.rank+1:
		case !l.rightmost(a.from) || !l.rightmost(a.to):
			if a.from.pos == 0 && a.to.pos == 0 {
				leftRouted = append(leftRouted, i)
				continue
			}
			fallthrough
		default:
			rightRouted = append(rightRouted, i)
		}
	}
	leftLanes, rightLanes := l.lanes(leftRouted), l.lanes(rightRouted)
	leftEdge := right
	for _, n := range l.nodes {
		leftEdge = min(leftEdge, n.x)
	}

	// Labels can reach past the lanes, so the bounds are known once they are drawn.
	lo, hi := leftEdge-float64(len(leftLanes))*laneGap, right+float64(len(rightLanes))*laneGap
	grow := func(l, h float64) { lo, hi = min(lo, l), max(hi, h) }

	g := graph{Name: w.Name, ID: "fsm", Full: full}
	if full {
		g.ID = "full"
	}
	if w.Start != nil {
		s := l.byKey[w.Start]
		g.Entry = &entry{X: s.cx(), Y: pad, Top: pad + 5, End: s.y - 1}
	}

	routed := func(i int) bool {
		_, left := leftLanes[i]
		_, onRight := rightLanes[i]
		return left || onRight || l.arcs[i].from == l.arcs[i].to
	}
	fanOut := make(map[*node][]int)
	fanIn := make(map[*node][]int)
	for i, a := range l.arcs {
		if !routed(i) {
			fanOut[a.from] = append(fanOut[a.from], i)
			fanIn[a.to] = append(fanIn[a.to], i)
		}
	}

	path := func(a arc, format string, args ...any) {
		e := edgePath{ID: fmt.Sprintf("e%d", len(g.Edges)), From: a.from.id, To: a.to.id, Resume: a.edge.Session == awf.Resume, D: fmt.Sprintf(format, args...)}
		e.Tip, e.Fields = edgeTip(a.from.state.Task, a.edge)
		g.Edges = append(g.Edges, e)
	}
	for i, a := range l.arcs {
		if a.from == a.to {
			// A circle on the top edge near the left corner, clear of the
			// edges that enter at the top centre and the lanes at the sides.
			x, y := a.from.x+loopInset, a.from.y
			top := y - loopLead
			path(a, "M%.1f,%.1f V%.1f A%d,%d 0 0 0 %.1f,%.1f V%.1f", x+loopR, y, top, loopR, loopR, x-loopR, top, y-1)
			grow(g.label(a.edge, x-loopR-6, top-loopR/2, "end"))
			continue
		}

		lane, left := leftLanes[i]
		rightLane, onRight := rightLanes[i]
		if left || onRight {
			if onRight {
				lane = rightLane
			}
			y1, y2 := a.from.midY()-5, a.to.midY()+5
			if a.back {
				y1, y2 = a.from.midY()+5, a.to.midY()-5
			}
			dir := 1.0
			if y2 < y1 {
				dir = -1
			}
			x, x1, x2, side := right+laneGap*float64(lane+1), a.from.right(), a.to.right()+1, 1.0
			if left {
				x, x1, x2, side = leftEdge-laneGap*float64(lane+1), a.from.x, a.to.x-1, -1
			}
			path(a, "M%.1f,%.1f H%.1f Q%.1f,%.1f %.1f,%.1f V%.1f Q%.1f,%.1f %.1f,%.1f H%.1f",
				x1, y1, x-corner*side, x, y1, x, y1+corner*dir, y2-corner*dir, x, y2, x-corner*side, y2, x2)
			// Beside the lane where it leaves its source, so labels of lanes
			// that run side by side do not meet.
			anchor := "start"
			if left {
				anchor = "end"
			}
			grow(g.label(a.edge, x+6*side, y1+dir*(nodeH/2+10), anchor))
			continue
		}

		out := fanOut[a.from]
		sx := a.from.cx() + spread(slices.Index(out, i), len(out), a.from.w)
		in := fanIn[a.to]
		tx := a.to.cx() + spread(slices.Index(in, i), len(in), a.to.w)
		sy, ty := a.from.bottom(), a.to.y-1
		mid := (sy + ty) / 2
		path(a, "M%.1f,%.1f C%.1f,%.1f %.1f,%.1f %.1f,%.1f", sx, sy, sx, mid, tx, mid, tx, ty)
		grow(g.label(a.edge, (sx+tx)/2, mid, "middle"))
	}
	if full {
		right, bottom := g.resources(l, hi)
		hi, g.Height = max(hi, right), max(bottom, 0)
	}

	for _, n := range l.nodes {
		cls := "node"
		if n.state.IsTerminal() {
			cls += " terminal"
		}
		if n.unreached {
			cls += " unreached"
		}
		if n.state == w.Start {
			cls += " start"
		}
		t := n.state.Task
		b := box{
			Made: madeTip(t),
			ID:   n.id, Name: t.Name, Tip: nodeTip(n.state), Class: cls, Terminal: n.state.IsTerminal(),
			X: n.x, Y: n.y, W: n.w, H: nodeH,
			InnerX: n.x + 3.5, InnerY: n.y + 3.5, InnerW: n.w - 7, InnerH: nodeH - 7,
			CX: n.cx() - float64(badges(t))*badgeW/2, TextY: n.midY() + 4.5,
		}
		x := n.right() - 12
		if len(t.Made()) > 0 {
			b.Artifact = &mark{X: x - 5, Y: n.midY()}
			x -= badgeW
		}
		if len(t.Uses) > 0 {
			b.Server = &mark{X: x - 5, Y: n.midY()}
		}
		g.Nodes = append(g.Nodes, b)
	}

	g.MinX = min(0, lo-pad)
	g.Width, g.Height = hi+pad-g.MinX, max(bottom, g.Height)+pad
	var b strings.Builder
	if err := pages.ExecuteTemplate(&b, "graph", g); err != nil {
		return "", err
	}
	return template.HTML(b.String()), nil
}

type graph struct {
	MinX, Width, Height float64
	Name, ID            string
	Full                bool
	Res                 []resBox
	Links               []edgePath
	Entry               *entry
	Edges               []edgePath
	Nodes               []box
	Labels              []edgeLabel
}

type entry struct{ X, Y, Top, End float64 }

type edgePath struct {
	ID, From, To, D, Class, Tip, Fields string
	Resume                              bool
}

type resBox struct {
	ID, Label, Href, Class, Tip string
	X, Y, W, H, TX, TY          float64
	D                           string
}

const (
	resH   = 28
	resGap = 10
	colGap = 56
)

type res struct {
	of                          any
	id, label, tip, href, class string
	from                        []float64
	box                         *resBox
}

// resources draws each server a task uses as a box holding the tools the
// document names for it, and the artifacts those tools and the tasks create.
// A task that uses a whole server links to the server's box, one that uses
// one tool links to that tool.
func (g *graph) resources(l *layered, hi float64) (float64, float64) {
	type group struct {
		srv    *res
		tools  []*res
		denied []*res
	}
	var groups []*group
	var arts []*res
	byServer := make(map[*awf.MCPServer]*group)
	ofRes := make(map[any]*res)
	newRes := func(of any, label, tip, href, class string) (*res, bool) {
		if r, ok := ofRes[of]; ok {
			return r, false
		}
		r := &res{id: fmt.Sprintf("r%d", len(ofRes)), of: of, label: label, tip: tip, href: href, class: class}
		ofRes[of] = r
		return r, true
	}
	groupOf := func(srv *awf.MCPServer) *group {
		if gr, ok := byServer[srv]; ok {
			return gr
		}
		r, _ := newRes(srv, srv.Name, serverTip(srv), "#mcp-"+srv.Name, "server")
		gr := &group{srv: r}
		byServer[srv] = gr
		groups = append(groups, gr)
		return gr
	}
	toolRes := func(t *awf.Tool) *res {
		gr := groupOf(t.Server)
		r, made := newRes(t, t.Name, t.String(), "#mcp-"+t.Server.Name, "tool")
		if made {
			gr.tools = append(gr.tools, r)
		}
		return r
	}
	artRes := func(a *awf.Artifact) *res {
		r, made := newRes(a, a.Name, a.Name+"\n"+a.Placement, "#art-"+a.Name, "artifact")
		if made {
			arts = append(arts, r)
		}
		return r
	}
	type link struct {
		from *node
		via  *res
		to   *res
	}
	var links []link
	for _, n := range l.nodes {
		t := n.state.Task
		for _, u := range t.Uses {
			to := groupOf(u.Server).srv
			if u.Tool != nil {
				to = toolRes(u.Tool)
			}
			to.from = append(to.from, n.midY())
			links = append(links, link{from: n, to: to})
			for _, tool := range u.Tools() {
				tr := toolRes(tool)
				for _, a := range tool.Artifacts {
					links = append(links, link{via: tr, to: artRes(a)})
				}
			}
		}
		for _, a := range t.Artifacts {
			ar := artRes(a)
			ar.from = append(ar.from, n.midY())
			links = append(links, link{from: n, to: ar})
		}
	}

	// A server's denied tools sit below its named ones, crossed out.
	type deniedTool struct {
		srv  *awf.MCPServer
		name string
	}
	for _, gr := range groups {
		srv := gr.srv.of.(*awf.MCPServer)
		for _, name := range srv.Deny {
			r, _ := newRes(deniedTool{srv, name}, name, srv.Name+"/"+name+"\nDenied: no task may call it", "#mcp-"+srv.Name, "tool denied")
			gr.denied = append(gr.denied, r)
		}
	}

	const head, inset, toolGap = 30.0, 8.0, 8.0
	toolW := 0.0
	for _, gr := range groups {
		toolW = max(toolW, float64(len(gr.srv.label))*labelChar+28)
		for _, r := range append(gr.tools, gr.denied...) {
			toolW = max(toolW, float64(len(r.label))*labelChar+28)
		}
	}
	groupW := toolW + 2*inset
	anchor := func(gr *group) float64 {
		ys := slices.Clone(gr.srv.from)
		for _, r := range gr.tools {
			ys = append(ys, r.from...)
		}
		return mean(ys)
	}
	slices.SortStableFunc(groups, func(a, b *group) int { return compareFloat(anchor(a), anchor(b)) })
	bottom, y := 0.0, 0.0
	var boxes []*resBox
	for _, gr := range groups {
		h := float64(resH)
		if n := float64(len(gr.tools) + len(gr.denied)); n > 0 {
			h = head + n*(resH+toolGap) - toolGap + inset
		}
		top := max(anchor(gr)-h/2, y, pad)
		gr.srv.box = &resBox{ID: gr.srv.id, Label: gr.srv.label, Href: gr.srv.href, Class: "server", Y: top, W: groupW, H: h}
		boxes = append(boxes, gr.srv.box)
		ty := top + head
		for _, r := range append(gr.tools, gr.denied...) {
			r.box = &resBox{ID: r.id, Label: r.label, Href: r.href, Class: r.class, Y: ty, W: toolW, H: resH}
			ty += resH + toolGap
		}
		y = top + h + resGap
		bottom = max(bottom, top+h)
	}
	for _, lk := range links {
		if lk.via != nil {
			lk.to.from = append(lk.to.from, lk.via.box.Y+resH/2)
		}
	}
	direct := make(map[*res]bool)
	for _, lk := range links {
		if lk.from != nil && lk.to.class == "artifact" {
			direct[lk.to] = true
		}
	}
	artW := 0.0
	for _, r := range arts {
		artW = max(artW, float64(len(r.label))*labelChar+28)
	}
	slices.SortStableFunc(arts, func(a, b *res) int { return compareFloat(mean(a.from), mean(b.from)) })
	y = 0
	for _, r := range arts {
		top := max(mean(r.from)-resH/2, y, pad)
		if direct[r] {
			for _, o := range boxes {
				if top < o.Y+o.H+resGap && top+resH+resGap > o.Y {
					top = o.Y + o.H + resGap
				}
			}
		}
		r.box = &resBox{ID: r.id, Label: r.label, Href: r.href, Class: "artifact", Y: top, W: artW, H: resH}
		y = top + resH + resGap
		bottom = max(bottom, top+resH)
	}

	x := hi + colGap
	for _, gr := range groups {
		b := gr.srv.box
		b.X, b.TX, b.TY = x, x+12, b.Y+resH/2+4
		if b.H > resH {
			b.TY = b.Y + head/2 + 5
		}
		for _, r := range append(gr.tools, gr.denied...) {
			t := r.box
			t.X, t.TX, t.TY = x+inset, x+inset+12, t.Y+resH/2+4
		}
	}
	if len(groups) > 0 {
		x += groupW + colGap
	}
	for _, r := range arts {
		b := r.box
		b.X, b.TX, b.TY = x, x+12, b.Y+resH/2+4
		b.D = fmt.Sprintf("M%.1f,%.1f H%.1f L%.1f,%.1f L%.1f,%.1f H%.1f Z", b.X, b.Y, b.X+b.W-10, b.X+b.W, b.Y+resH/2, b.X+b.W-10, b.Y+resH, b.X)
	}
	if len(arts) > 0 {
		x += artW + colGap
	}
	right := max(hi, x-colGap)

	parent := make(map[*res]*res)
	for _, gr := range groups {
		for _, r := range gr.tools {
			parent[r] = gr.srv
		}
	}
	// Lines entering one box fan out around the middle of its left side, or of
	// its header when it holds tools, in the order of the rows they leave.
	arrivals := make(map[*res][]float64)
	for _, lk := range links {
		y := 0.0
		if lk.from != nil {
			y = lk.from.midY()
		} else {
			y = lk.via.box.Y
		}
		arrivals[lk.to] = append(arrivals[lk.to], y)
	}
	for _, ys := range arrivals {
		slices.Sort(ys)
	}
	entry := func(r *res, fromY float64) (float64, float64) {
		mid, h := r.box.Y+resH/2, float64(resH)
		if r.class == "server" && r.box.H > resH {
			mid, h = r.box.Y+head/2, head
		}
		ys := arrivals[r]
		i := float64(slices.Index(ys, fromY))
		off := (i - float64(len(ys)-1)/2) * 4
		off = max(min(off, h*.3), -h*.3)
		return r.box.X, mid + off
	}
	// lead is where the straight run into a box begins: outside the server
	// box for a tool inside it, so the line crosses its border flat.
	lead := func(r *res) float64 {
		if p, ok := parent[r]; ok {
			return p.box.X - 10
		}
		return r.box.X - 14
	}
	// curve bends from x1, y1 to a straight run from xe into x2, y2, so the
	// arrowhead lies flat against the box it enters.
	curve := func(x1, y1, xe, x2, y2 float64) string {
		k := max((xe-x1)/2, 24)
		return fmt.Sprintf("C%.1f,%.1f %.1f,%.1f %.1f,%.1f H%.1f", x1+k, y1, xe-k, y2, xe, y2, x2-1)
	}
	route := func(n *node, r *res) string {
		tx, ty := entry(r, n.midY())
		xe := lead(r)
		if l.rightmost(n) {
			return fmt.Sprintf("M%.1f,%.1f ", n.right(), n.midY()) + curve(n.right(), n.midY(), xe, tx, ty)
		}
		rank := l.ranks[n.rank]
		px, py := rank[len(rank)-1].right()+12, n.bottom()+gapY/4
		ex := n.right() - 10
		return fmt.Sprintf("M%.1f,%.1f C%.1f,%.1f %.1f,%.1f %.1f,%.1f ", ex, n.bottom(), ex, py, ex+16, py, (ex+px)/2, py) +
			fmt.Sprintf("L%.1f,%.1f ", px, py) + curve(px, py, xe, tx, ty)
	}
	seen := make(map[string]bool)
	add := func(e edgePath) {
		if key := e.From + " " + e.To + " " + e.D; !seen[key] {
			seen[key] = true
			g.Links = append(g.Links, e)
		}
	}
	for _, gr := range groups {
		for _, r := range gr.tools {
			add(edgePath{From: gr.srv.id, To: r.id, Class: "holds"})
		}
	}
	for _, lk := range links {
		class := "creates"
		if lk.to.class != "artifact" {
			class = "calls"
		}
		if lk.via != nil {
			t := lk.via.box
			ax, ay := entry(lk.to, t.Y)
			add(edgePath{From: lk.via.id, To: lk.to.id, Class: class, D: fmt.Sprintf("M%.1f,%.1f ", t.X+t.W, t.Y+resH/2) + curve(t.X+t.W, t.Y+resH/2, lead(lk.to), ax, ay)})
			continue
		}
		add(edgePath{From: lk.from.id, To: lk.to.id, Class: class, D: route(lk.from, lk.to)})
	}
	for _, gr := range groups {
		gr.srv.box.Tip = gr.srv.tip
		g.Res = append(g.Res, *gr.srv.box)
		for _, r := range append(gr.tools, gr.denied...) {
			r.box.Tip = r.tip
			g.Res = append(g.Res, *r.box)
		}
	}
	for _, r := range arts {
		r.box.Tip = r.tip
		g.Res = append(g.Res, *r.box)
	}
	return right, bottom
}

func mean(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	sum := 0.0
	for _, x := range v {
		sum += x
	}
	return sum / float64(len(v))
}

type box struct {
	ID, Name, Class, Made  string
	Tip                    string
	Terminal               bool
	Server, Artifact       *mark
	X, Y, W                float64
	H                      int
	InnerX, InnerY, InnerW float64
	InnerH                 int
	CX, TextY              float64
}

type mark struct{ X, Y float64 }

// edgeTip describes a transition: its endpoints, outcome and policy as tip
// lines, and the result it carries as one line per field, name and type
// separated by a tab, with a third "?" column when the field is optional.
func edgeTip(from *awf.Task, e awf.Edge) (string, string) {
	lines := []string{from.Name + " → " + e.To.Task.Name}
	schema := from.Output
	if e.On != nil {
		schema = e.On.Schema
		lines = append(lines, "On "+e.On.Name)
	} else {
		lines = append(lines, "")
	}
	var policy []string
	if e.Retries != nil {
		policy = append(policy, fmt.Sprintf("%d retries", *e.Retries))
	}
	if e.Session == awf.Resume {
		policy = append(policy, "resumes the session")
	}
	if len(policy) > 0 {
		lines = append(lines, strings.Join(policy, ", "))
	}
	var fields []string
	switch v := schemaView(schema); {
	case v == nil:
		fields = append(fields, "\tany")
	case len(v.Fields) == 0:
		fields = append(fields, "\t"+v.Type)
	default:
		for _, f := range v.Fields {
			line := f.Name + "\t" + f.Type
			if !f.Required {
				line += "\t?"
			}
			fields = append(fields, line)
		}
	}
	return strings.Join(lines, "\n"), strings.Join(fields, "\n")
}

// serverTip describes a server: its endpoint, then one "Key: value" line per
// setting. A value of several items separates them with " | ", and a value
// the document sets is wrapped in backticks.
func serverTip(s *awf.MCPServer) string {
	start := s.URL
	switch {
	case s.Package != nil:
		start = packageText(s.Package)
	case start == "":
		start = s.Command
	}
	lines := []string{s.Name, start, "Transport: " + string(s.Transport)}
	if len(s.Args) > 0 {
		lines = append(lines, "Args: "+strings.Join(s.Args, " | "))
	}
	if len(s.Env) > 0 {
		lines = append(lines, "Env: "+varsText(s.Env))
	}
	if len(s.Headers) > 0 {
		lines = append(lines, "Headers: "+varsText(s.Headers))
	}
	if o := s.OAuth; o != nil {
		if o.ClientID != "" {
			lines = append(lines, "OAuth client: "+o.ClientID)
		}
		if len(o.Scopes) > 0 {
			lines = append(lines, "OAuth scopes: "+strings.Join(o.Scopes, " | "))
		}
	}
	if s.Timeout > 0 {
		lines = append(lines, "Timeout: `"+millis(s.Timeout)+"` per call")
	}
	return strings.Join(lines, "\n")
}

func varsText(vars []awf.Var) string {
	out := make([]string, len(vars))
	for i, v := range vars {
		out[i] = v.Name + "=" + v.Value
	}
	return strings.Join(out, " | ")
}

func nodeTip(s *awf.State) string {
	return s.Task.Name + "\n" + s.Task.Summary
}

// madeTip lists, one line per entry, what a task reaches outside the graph:
// "use", an entry of its uses, and the artifacts that entry's tools create;
// then "art" and each artifact the task creates through no tool. Fields are
// separated by tabs, and artifact names by commas.
func madeTip(t *awf.Task) string {
	made := t.Made()
	var lines []string
	for _, u := range t.Uses {
		var arts []string
		for _, m := range made {
			if m.Tool != nil && slices.Contains(u.Tools(), m.Tool) {
				arts = append(arts, m.Artifact.Name)
			}
		}
		lines = append(lines, "use\t"+u.String()+"\t"+strings.Join(arts, ","))
	}
	for _, m := range made {
		if m.Tool == nil {
			lines = append(lines, "art\t"+m.Artifact.Name)
		}
	}
	return strings.Join(lines, "\n")
}

type edgeLabel struct {
	X, Y, DY           float64
	Anchor, On, Policy string
	Edge, Tip, Fields  string
}

func (l *layered) rightmost(n *node) bool {
	return n.pos == len(l.ranks[n.rank])-1
}

// spread offsets the i-th of n edges sharing a node side so they fan out.
func spread(i, n int, width float64) float64 {
	if n < 2 {
		return 0
	}
	step := min(18, (width-24)/float64(n-1))
	return (float64(i) - float64(n-1)/2) * step
}

// label draws the outcome and policy of the edge drawn last at x, y,
// anchored there as SVG text-anchor does, and returns the horizontal bounds
// of the text.
func (g *graph) label(e awf.Edge, x, y float64, anchor string) (float64, float64) {
	var policy []string
	if e.Retries != nil {
		policy = append(policy, fmt.Sprintf("%d retries", *e.Retries))
	}
	if e.Session == awf.Resume {
		policy = append(policy, "resume")
	}
	if e.On == nil && len(policy) == 0 {
		return x, x
	}
	lines := 0
	if e.On != nil {
		lines++
	}
	if len(policy) > 0 {
		lines++
	}
	drawn := g.Edges[len(g.Edges)-1]
	l := edgeLabel{X: x, Y: y - float64(lines-1)*7 + 4, Anchor: anchor, Policy: strings.Join(policy, ", "), Edge: drawn.ID, Tip: drawn.Tip, Fields: drawn.Fields}
	if e.On != nil {
		l.On = e.On.Name
	}
	if e.On != nil {
		l.DY = 14
	}
	g.Labels = append(g.Labels, l)
	width := float64(max(len(l.On), len(l.Policy))) * labelChar
	switch anchor {
	case "end":
		return x - width, x
	case "middle":
		return x - width/2, x + width/2
	}
	return x, x + width
}
