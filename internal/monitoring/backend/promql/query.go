package promql

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql/parser"

	"github.com/cloud-barista/ai-o11y/internal/monitoring"
)

// DefaultResolution is the step of the subquery a window needs when it cannot
// be folded into the expression. It matches the collection interval, so the
// subquery sees each sample about once.
const DefaultResolution = 30 * time.Second

// MinRateRange is the shortest range a rate gets: two collection intervals,
// so rate has two samples.
const MinRateRange = time.Minute

// ErrTwoStage is returned by Render for a top-k that one query cannot
// express; see TwoStage. Pick the series with RenderTopK as an instant query
// first, then Render the query for the picked targets without TopK.
var ErrTwoStage = errors.New("top-k takes two stages: RenderTopK, then Render for the picked targets")

// ErrInvalidQuery wraps every reason a QueryRequest cannot be rendered, so a
// caller can tell a query it should not have sent from a storage failure.
var ErrInvalidQuery = errors.New("invalid query")

func invalid(err error) error {
	if err == nil || errors.Is(err, ErrInvalidQuery) || errors.Is(err, ErrTwoStage) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrInvalidQuery, err)
}

// TwoStage reports whether the top-k of q needs a query of its own: topk in a
// range query picks again at every step, so the series would change along the
// graph.
func TwoStage(q monitoring.QueryRequest) bool {
	return q.TopK != nil && q.Step > 0
}

// Renderer turns a QueryRequest into PromQL from the field's binding. Every
// expression is built as a syntax tree and printed, never assembled as text.
type Renderer struct {
	Catalog  monitoring.FieldCatalog
	Bindings *Bindings
	// Resolution is the subquery step; zero means DefaultResolution.
	Resolution time.Duration
	// RateRange is the range of a rate the query does not set. Zero takes the
	// graph's step, at least MinRateRange, the way the screens take each
	// counter's change from one graph interval to the next; an instant query
	// gets MinRateRange.
	RateRange time.Duration
}

// Render returns the PromQL for q. Every target must have an entity id. The
// result is evaluated as an instant query when q.Step is zero and as a range
// query with that step otherwise; the step is a request parameter, not part
// of the expression.
func (r Renderer) Render(q monitoring.QueryRequest) (string, error) {
	expr, err := r.render(q)
	return expr, invalid(err)
}

func (r Renderer) render(q monitoring.QueryRequest) (string, error) {
	f, expr, err := r.perTarget(q)
	if err != nil {
		return "", err
	}
	if q.TopK != nil {
		if TwoStage(q) {
			return "", ErrTwoStage
		}
		if expr, err = r.topK(f, expr, *q.TopK); err != nil {
			return "", err
		}
	}
	return checked(expr)
}

// RenderTopK returns the instant query of the first stage of a two-stage
// top-k: the series ranked over the whole graph range, Start to End, with the
// Window function (average when none), evaluated at End.
func (r Renderer) RenderTopK(q monitoring.QueryRequest) (string, error) {
	expr, err := r.renderTopK(q)
	return expr, invalid(err)
}

func (r Renderer) renderTopK(q monitoring.QueryRequest) (string, error) {
	if q.TopK == nil {
		return "", errors.New("query has no top-k")
	}
	if q.Step > 0 {
		span := q.End.Sub(q.Start)
		if q.Start.IsZero() || q.End.IsZero() || span <= 0 {
			return "", fmt.Errorf("a graph top-k needs a range, got %v to %v", q.Start, q.End)
		}
		fn := q.Window.Fn
		if fn == "" {
			fn = monitoring.AggAvg
		}
		q.Window = monitoring.Agg{Fn: fn, Range: span}
	}
	f, expr, err := r.perTarget(q)
	if err != nil {
		return "", err
	}
	if expr, err = r.topK(f, expr, *q.TopK); err != nil {
		return "", err
	}
	return checked(expr)
}

// perTarget builds everything but the top-k: the field's expression per
// collector over the targets with the window, joined, then Within and Across.
//
// A field several collectors fill, such as gpu.utilization from nvidia-smi and
// amd-smi, takes each collector's expression with its window and joins them
// with or, in collector name order, before Within and Across: a VM reporting
// through either collector, or both (one GPU of each vendor), keeps its
// series. Joined after Across, the collectors' aggregates would carry the same
// labels and or would drop all but the first.
func (r Renderer) perTarget(q monitoring.QueryRequest) (monitoring.Field, parser.Expr, error) {
	if r.Catalog == nil || r.Bindings == nil {
		return monitoring.Field{}, nil, errors.New("renderer has no catalog or bindings")
	}
	f, err := r.Catalog.Lookup(q.Field)
	if err != nil {
		return f, nil, err
	}
	bases, err := r.Bindings.bases(f)
	if err != nil {
		return f, nil, err
	}
	matchers, err := r.selector(f, q)
	if err != nil {
		return f, nil, err
	}
	var parts []parser.Expr
	for _, collector := range slices.Sorted(maps.Keys(bases)) {
		e := bases[collector]
		if fill, ok := reporting[collector]; ok && q.FillZero && f.ZeroFill {
			e = or(paren(e), paren(fill()))
		}
		part, err := r.window(f, e, matchers, q.Window, q.Step)
		if err != nil {
			return f, nil, err
		}
		parts = append(parts, part)
	}
	expr := anyOf(parts)
	if q.Within != nil {
		if expr, err = r.within(f, expr, parts, *q.Within); err != nil {
			return f, nil, err
		}
	}
	expr, err = r.across(f, expr, q.Across, q.GroupBy)
	return f, expr, err
}

// anyOf joins the collectors' expressions with or; one is left as it is.
func anyOf(parts []parser.Expr) parser.Expr {
	out := parts[0]
	if len(parts) == 1 {
		return out
	}
	out = paren(out)
	for _, p := range parts[1:] {
		out = or(out, paren(p))
	}
	return out
}

// selector is the matchers every stored series of q gets: the targets' entity
// ids and the sub-target filter. The ids are sorted and deduplicated, so one
// set of targets always renders the same text and a results cache keyed by
// query text keeps hitting.
func (r Renderer) selector(f monitoring.Field, q monitoring.QueryRequest) ([]*labels.Matcher, error) {
	if len(q.Targets) == 0 {
		return nil, errors.New("query has no targets")
	}
	ids := make([]string, 0, len(q.Targets))
	for _, t := range q.Targets {
		if t.EntityID == "" {
			return nil, fmt.Errorf("target %q has no key", t.Name)
		}
		ids = append(ids, t.EntityID)
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	var out []*labels.Matcher
	if len(ids) == 1 {
		out = append(out, labels.MustNewMatcher(labels.MatchEqual, entity, ids[0]))
	} else {
		quoted := make([]string, len(ids))
		for i, id := range ids {
			quoted[i] = regexp.QuoteMeta(id)
		}
		out = append(out, labels.MustNewMatcher(labels.MatchRegexp, entity, strings.Join(quoted, "|")))
	}
	for _, kind := range slices.Sorted(maps.Keys(q.Sub)) {
		l, err := r.subLabel(f, kind)
		if err != nil {
			return nil, err
		}
		out = append(out, labels.MustNewMatcher(labels.MatchEqual, l, q.Sub[kind]))
	}
	return out, nil
}

// subLabel is the stored label of a sub-target kind f is split by.
func (r Renderer) subLabel(f monitoring.Field, kind string) (string, error) {
	if !slices.Contains(monitoring.SubKinds(f.TargetKind()), kind) {
		return "", fmt.Errorf("field %s is per %s, not per %s", f.Name, f.TargetKind(), kind)
	}
	l, ok := r.Bindings.label(kind)
	if !ok {
		return "", fmt.Errorf("no label for %s", kind)
	}
	return l, nil
}

// inject adds matchers to every selector of e and sets the range of every
// rate that has none.
func inject(e parser.Expr, matchers []*labels.Matcher, rng time.Duration) {
	parser.Inspect(e, func(n parser.Node, _ []parser.Node) error {
		switch v := n.(type) {
		case *parser.VectorSelector:
			v.LabelMatchers = append(v.LabelMatchers, matchers...)
		case *parser.MatrixSelector:
			if v.Range == 0 {
				v.Range = rng
			}
		}
		return nil
	})
}

// window fills in the selectors and applies the time window. A rate averaged
// over the window only needs its range set to the window, since a rate is
// already the average over its range. Anything else goes through a subquery:
// the expression evaluated every Resolution over the window, then aggregated.
func (r Renderer) window(f monitoring.Field, e parser.Expr, matchers []*labels.Matcher, w monitoring.Agg, graphStep time.Duration) (parser.Expr, error) {
	rateRange := r.RateRange
	if rateRange <= 0 {
		rateRange = max(graphStep, MinRateRange)
	}
	switch {
	case w.Fn == "" && w.Range == 0:
		inject(e, matchers, rateRange)
		return e, nil
	case w.Fn == "" || w.Range <= 0:
		return nil, fmt.Errorf("window needs both a function and a positive range, got %q over %v", w.Fn, w.Range)
	}
	if f.Kind == monitoring.KindInfo {
		return nil, fmt.Errorf("field %q carries labels, not values, and takes no window", f.Name)
	}
	if f.Kind == monitoring.KindRate && w.Fn == monitoring.AggAvg {
		inject(e, matchers, w.Range)
		return e, nil
	}
	fn, ok := overTime[w.Fn]
	if !ok {
		return nil, fmt.Errorf("unknown window function %q", w.Fn)
	}
	step := r.Resolution
	if step <= 0 {
		step = DefaultResolution
	}
	if w.Range < step {
		return nil, fmt.Errorf("window %v is shorter than the resolution %v", w.Range, step)
	}
	inject(e, matchers, rateRange)
	return &parser.Call{
		Func: parser.Functions[fn],
		Args: parser.Expressions{&parser.SubqueryExpr{Expr: paren(e), Range: w.Range, Step: step}},
	}, nil
}

var overTime = map[monitoring.AggFn]string{
	monitoring.AggAvg:   "avg_over_time",
	monitoring.AggMin:   "min_over_time",
	monitoring.AggMax:   "max_over_time",
	monitoring.AggSum:   "sum_over_time",
	monitoring.AggCount: "count_over_time",
	monitoring.AggLast:  "last_over_time",
}

// aggregators are the functions that combine series, inside a VM or across
// targets.
var aggregators = map[monitoring.AggFn]parser.ItemType{
	monitoring.AggAvg:   parser.AVG,
	monitoring.AggMin:   parser.MIN,
	monitoring.AggMax:   parser.MAX,
	monitoring.AggSum:   parser.SUM,
	monitoring.AggCount: parser.COUNT,
}

// within collapses a sub-target kind in expr, keeping every other label the
// collectors' expressions, parts, group by; they must group by the same.
func (r Renderer) within(f monitoring.Field, expr parser.Expr, parts []parser.Expr, w monitoring.Reduce) (parser.Expr, error) {
	op, ok := aggregators[w.Fn]
	if !ok {
		return nil, fmt.Errorf("unknown function %q to reduce within a target", w.Fn)
	}
	if len(monitoring.SubKinds(f.TargetKind())) == 0 {
		return nil, fmt.Errorf("field %q has one series per VM; there is nothing to reduce", f.Name)
	}
	l, err := r.subLabel(f, w.Kind)
	if err != nil {
		return nil, err
	}
	keep, err := groupingOf(parts[0])
	if err != nil {
		return nil, err
	}
	for _, p := range parts[1:] {
		other, err := groupingOf(p)
		if err != nil {
			return nil, err
		}
		if !slices.Equal(slices.Sorted(slices.Values(keep)), slices.Sorted(slices.Values(other))) {
			return nil, fmt.Errorf("field %q: its collectors' expressions group by %v and %v", f.Name, keep, other)
		}
	}
	keep = slices.DeleteFunc(keep, func(x string) bool { return x == l })
	if !slices.Contains(keep, entity) {
		return nil, fmt.Errorf("field %q: expression does not group by %s", f.Name, entity)
	}
	return agg(op, expr, keep...), nil
}

// across combines the targets, keeping the GroupBy kinds' labels.
func (r Renderer) across(f monitoring.Field, expr parser.Expr, fn monitoring.AggFn, groupBy []string) (parser.Expr, error) {
	if fn == "" {
		if len(groupBy) > 0 {
			return nil, errors.New("group by needs a function to combine the targets with")
		}
		return expr, nil
	}
	op, ok := aggregators[fn]
	if !ok {
		return nil, fmt.Errorf("unknown function %q to combine targets", fn)
	}
	by := make([]string, 0, len(groupBy))
	for _, kind := range groupBy {
		l, err := r.subLabel(f, kind)
		if err != nil {
			return nil, err
		}
		by = append(by, l)
	}
	return agg(op, expr, by...), nil
}

func (r Renderer) topK(f monitoring.Field, expr parser.Expr, k monitoring.TopK) (parser.Expr, error) {
	if k.N <= 0 {
		return nil, fmt.Errorf("top-k needs a positive count, got %d", k.N)
	}
	var op parser.ItemType = parser.BOTTOMK
	if k.Desc {
		op = parser.TOPK
	}
	e := &parser.AggregateExpr{Op: op, Expr: expr, Param: num(float64(k.N))}
	if k.PerKind != "" {
		l, err := r.subLabel(f, k.PerKind)
		if err != nil {
			return nil, err
		}
		e.Grouping = []string{l}
	}
	return e, nil
}

// groupingOf returns the labels the outermost aggregation of e keeps, looking
// through parentheses, functions, subqueries and the left side of arithmetic.
func groupingOf(e parser.Expr) ([]string, error) {
	node := parser.Node(e)
	for node != nil {
		switch n := node.(type) {
		case *parser.AggregateExpr:
			if n.Without {
				return nil, fmt.Errorf("cannot tell the labels of %q: it aggregates without labels", e)
			}
			return slices.Clone(n.Grouping), nil
		case *parser.ParenExpr:
			node = n.Expr
		case *parser.SubqueryExpr:
			node = n.Expr
		case *parser.Call:
			node = firstVector(n.Args)
		case *parser.BinaryExpr:
			if _, ok := n.LHS.(*parser.NumberLiteral); ok {
				node = n.RHS
			} else {
				node = n.LHS
			}
		default:
			node = nil
		}
	}
	return nil, fmt.Errorf("cannot tell the labels of %q", e)
}

func firstVector(args parser.Expressions) parser.Node {
	for _, a := range args {
		switch a.Type() {
		case parser.ValueTypeVector, parser.ValueTypeMatrix:
			return a
		}
	}
	return nil
}

// checked prints e and parses it back, so a builder bug shows up here rather
// than as a storage error.
func checked(e parser.Expr) (string, error) {
	s := e.String()
	if _, err := parser.NewParser(parser.Options{}).ParseExpr(s); err != nil {
		return "", fmt.Errorf("rendered invalid PromQL: %w\n%s", err, s)
	}
	return s, nil
}
