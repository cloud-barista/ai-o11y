package promql

import (
	"github.com/prometheus/common/model"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql/parser"

	"github.com/cloud-barista/ai-o11y/internal/monitoring"
)

// Expressions are built as PromQL syntax trees, never as text: the
// Prometheus parser's own node types, printed with String(). The helpers
// below keep the computed fields short.
//
// A selector built here names a stored series and the label values that pick
// it. The targets' entity ids and a request's sub-target filter are added when
// a query is rendered (inject), and a rate's range, left zero here, is set
// then too.

// entity is the label every series of a VM carries.
const entity = monitoring.LabelEntityID

// sel selects the stored series metric, keeping the given label values.
func sel(metric string, ms ...*labels.Matcher) *parser.VectorSelector {
	all := make([]*labels.Matcher, 0, len(ms)+1)
	all = append(all, ms...)
	all = append(all, labels.MustNewMatcher(labels.MatchEqual, model.MetricNameLabel, metric))
	return &parser.VectorSelector{Name: metric, LabelMatchers: all}
}

// eq keeps the series whose label has value.
func eq(label, value string) *labels.Matcher {
	return labels.MustNewMatcher(labels.MatchEqual, label, value)
}

// rate is the per-second rate of a counter; its range is set at render time.
func rate(v *parser.VectorSelector) parser.Expr {
	return &parser.Call{
		Func: parser.Functions["rate"],
		Args: parser.Expressions{&parser.MatrixSelector{VectorSelector: v}},
	}
}

func agg(op parser.ItemType, e parser.Expr, by ...string) *parser.AggregateExpr {
	return &parser.AggregateExpr{Op: op, Expr: e, Grouping: by}
}

// sumBy adds up the series of e, keeping the labels by.
func sumBy(e parser.Expr, by ...string) parser.Expr { return agg(parser.SUM, e, by...) }

// maxBy keeps the highest series of e for each value of the labels by.
func maxBy(e parser.Expr, by ...string) parser.Expr { return agg(parser.MAX, e, by...) }

func num(v float64) *parser.NumberLiteral { return &parser.NumberLiteral{Val: v} }

func paren(e parser.Expr) parser.Expr { return &parser.ParenExpr{Expr: e} }

func binary(op parser.ItemType, a, b parser.Expr) parser.Expr {
	return &parser.BinaryExpr{Op: op, LHS: a, RHS: b, VectorMatching: matching(op, a, b)}
}

// matching is the vector matching the parser gives a binary expression: none
// when a side is a number, many-to-many for or, one-to-one otherwise.
func matching(op parser.ItemType, a, b parser.Expr) *parser.VectorMatching {
	if a.Type() != parser.ValueTypeVector || b.Type() != parser.ValueTypeVector {
		return nil
	}
	if op.IsSetOperator() {
		return &parser.VectorMatching{Card: parser.CardManyToMany}
	}
	return &parser.VectorMatching{Card: parser.CardOneToOne}
}

func div(a, b parser.Expr) parser.Expr { return binary(parser.DIV, a, b) }
func mul(a, b parser.Expr) parser.Expr { return binary(parser.MUL, a, b) }
func sub(a, b parser.Expr) parser.Expr { return binary(parser.SUB, a, b) }
func or(a, b parser.Expr) parser.Expr  { return binary(parser.LOR, a, b) }

// percent turns a percentage into a share.
func percent(e parser.Expr) parser.Expr { return div(e, num(100)) }

// mib turns mebibytes into bytes.
func mib(e parser.Expr) parser.Expr { return mul(e, num(1048576)) }
