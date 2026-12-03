package dsl

import "testing"

// ADR 0013 Part A — FQN is first-class ADDNODE syntax.

func TestParseAddNodeFQN(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"ADDNODE Table FQN hr.employee.id name=emp", "hr.employee.id"},
		{"ADDNODE Table FQN a.b.c", "a.b.c"},
		{"ADDNODE Table FQN 'quoted.name'", "quoted.name"},
		{"ADDNODE Table name=emp", ""},
	}
	for _, c := range cases {
		prog, err := NewParser(c.in).ParseProgram()
		if err != nil {
			t.Fatalf("%q: %v", c.in, err)
		}
		if prog.Write == nil {
			t.Fatalf("%q: not a write", c.in)
		}
		if prog.Write.FQN != c.want {
			t.Fatalf("%q: FQN = %q, want %q", c.in, prog.Write.FQN, c.want)
		}
	}
}

func TestParseAddNodeFQNKeepsProps(t *testing.T) {
	prog, err := NewParser("ADDNODE Table FQN hr.employee.id name=emp").ParseProgram()
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(prog.Write.Props) != 1 || prog.Write.Props[0].Key != "name" {
		t.Fatalf("props = %+v", prog.Write.Props)
	}
}

func TestParseConnectByDottedName(t *testing.T) {
	prog, err := NewParser("CONNECT hr.employee.id --has--> hr.employee.id.email").ParseProgram()
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if prog.Write == nil || prog.Write.Edge == nil {
		t.Fatal("not a connect")
	}
	if prog.Write.Edge.From != "hr.employee.id" {
		t.Fatalf("from = %q", prog.Write.Edge.From)
	}
	if prog.Write.Edge.To != "hr.employee.id.email" {
		t.Fatalf("to = %q", prog.Write.Edge.To)
	}
}

// A literal numeric id still parses as an endpoint.
func TestParseConnectNumericID(t *testing.T) {
	if _, err := NewParser("CONNECT 1 --has--> 2").ParseProgram(); err != nil {
		t.Fatalf("parse: %v", err)
	}
}
