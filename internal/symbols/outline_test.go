package symbols

import (
	"fmt"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui/editor"
)

// render writes an outline a line a symbol, children indented, with the
// container when it is not the symbol around it.
func render(syms []Symbol) string {
	var b strings.Builder
	var walk func([]Symbol, string, int)
	walk = func(syms []Symbol, parent string, depth int) {
		for _, s := range syms {
			fmt.Fprintf(&b, "%s%s %s", strings.Repeat("  ", depth), s.Kind, s.Name)
			if s.Container != parent {
				fmt.Fprintf(&b, " in %s", s.Container)
			}
			b.WriteByte('\n')
			walk(s.Children, s.Name, depth+1)
		}
	}
	walk(syms, "", 0)
	return b.String()
}

func outlineOf(t *testing.T, path, src string) ([]Symbol, bool) {
	t.Helper()
	l := languageFor(path)
	if l == nil {
		t.Fatalf("no language for %s", path)
	}
	return parseOutline(l, []byte(src))
}

var outlineTests = []struct {
	path, src, want string
}{
	{"a.go", `package p

import "fmt"

const A = 1

const (
	B, C = 2, 3
	D    = iota
)

var x, y int

var (
	z = 1
)

type T struct {
	F, G int
	*Embedded
	io.Reader
	Inner struct{ H int }
}

type I interface {
	M(a int) error
	fmt.Stringer
}

type (
	Alias = int
	Gen[K comparable] struct{}
	Func func(int) bool
)

func F() {
	var local int
	_ = local
}

func (t *T) Method()     {}
func (g Gen[K]) Other()  {}
func (l *Gen[K]) Third() {}
`, `constant A
constant B
constant C
constant D
variable x
variable y
variable z
struct T
  field F
  field G
  field Inner
    field H
interface I
  method M
type Alias
struct Gen
type Func
function F
method Method in T
method Other in Gen
method Third in Gen
`},

	{"a.ts", `import { x } from "y";
export const A = 1, B = 2;
let c = 3;
var d = 4;
export const f = (a: number) => a;
const g = function () {};
export function h<T>(a: T): T {
  const local = 1;
  function inner() {}
  return a;
}
export default class K<T> extends Base implements I {
  static s = 1;
  private p: number;
  #q = 2;
  constructor(public x: number) { super(); }
  m(): void {}
  get v() { return 1; }
  async *gen() {}
  ["computed"]() {}
}
abstract class Abs { abstract am(): void; }
export interface I { prop: string; meth(a: number): void; (call: number): void; }
type Al = string | number;
enum E { One, Two = 2 }
namespace NS { export const inNs = 1; }
declare module "mod" { export function df(): void; }
function* genf() {}
export default function () {}
`, `constant A
constant B
variable c
variable d
function f
function g
function h
  function inner
class K
  field s
  field p
  field #q
  constructor constructor
  method m
  method v
  method gen
class Abs
  method am
interface I
  field prop
  method meth
type Al
enum E
  constant One
  constant Two
module NS
function df
function genf
`},

	{"a.tsx", `import React from "react";
interface Props { title: string }
export function Card({ title }: Props) {
  return <div className="card">{title}</div>;
}
export const List = () => <ul><li /></ul>;
class Old extends React.Component<Props> {
  render() { return <Card title="x" />; }
}
`, `interface Props
  field title
function Card
function List
class Old
  method render
`},

	{"a.jsx", `export const A = 1;
class K extends React.Component {
  state = {};
  static #priv = 1;
  constructor(props) { super(props); }
  render() { return <div className="x">{this.state.a}</div>; }
}
export default function App() { return <K/>; }
const Comp = () => <span/>;
function* gen() {}
module.exports = { f() {} };
`, `constant A
class K
  field state
  field #priv
  constructor constructor
  method render
function App
function Comp
function gen
method f
`},

	{"a.py", `import os
X = 1
y: int = 2
a, b = 1, 2

@decorator
def f(a, b=1):
    local = 1
    def inner():
        pass
    return a

class C(Base):
    attr = 1
    typed: str
    def __init__(self):
        self.x = 1
    @property
    def p(self):
        return 1
    async def am(self):
        pass
    class Nested:
        pass

async def g():
    pass
`, `variable X
variable y
function f
  function inner
class C
  field attr
  field typed
  method __init__
  method p
  method am
  class Nested
function g
`},

	{"a.rs", `use std::fmt;
pub const MAX: u32 = 10;
static mut COUNTER: u32 = 0;
pub struct Point<T> { pub x: T, y: T }
struct Tuple(i32, i32);
pub enum Shape { Circle(f64), Rect { w: f64, h: f64 }, Empty }
union U { a: u32 }
pub trait Draw {
    fn draw(&self);
    fn name(&self) -> String { String::new() }
    const ID: u32;
    type Out;
}
type Alias = Vec<u8>;
impl<T> Point<T> {
    pub fn new(x: T, y: T) -> Self { Point { x, y } }
}
impl fmt::Display for Point<i32> {
    fn fmt(&self, f: &mut fmt::Formatter) -> fmt::Result { Ok(()) }
}
impl crate::m::Foo { fn bar() {} }
mod inner {
    pub fn helper() { fn nested() {} }
}
macro_rules! my_macro { () => {} }
fn main() { let local = 1; }
extern "C" { fn ext(); }
`, `constant MAX
variable COUNTER
struct Point
  field x
  field y
struct Tuple
enum Shape
  constant Circle
  constant Rect
    field w
    field h
  constant Empty
struct U
  field a
interface Draw
  method draw
  method name
  constant ID
  type Out
type Alias
method new in Point
method fmt in Point
method bar in Foo
module inner
  function helper
    function nested
function my_macro
function main
function ext
`},

	{"a.c", `#include <stdio.h>
#define MAX 10
#define SQ(x) ((x)*(x))
int global = 1;
static const char *names[] = {"a"};
extern int ext;
int proto(int a);
struct point { int x, y; struct { int z; } inner; };
typedef struct node { struct node *next; } Node;
typedef int myint;
union u { int a; float b; };
enum color { RED, GREEN = 2 };
static int *ptrfn(void) { return 0; }
int main(int argc, char **argv) { int local = 0; return local; }
`, `constant MAX
function SQ
variable global
variable names
struct point
  field x
  field y
  field inner
    field z
type Node
  struct node
    field next
type myint
struct u
  field a
  field b
enum color
  constant RED
  constant GREEN
function ptrfn
function main
`},

	{"a.h", `#ifndef A_H
#define A_H
extern int shared;
int counter;
int api(void);
typedef struct { int x; } Pair;
#endif
`, `variable counter
type Pair
  field x
`},

	{"a.cpp", `namespace ns {
class Foo : public Bar {
public:
  Foo();
  ~Foo();
  void method(int a);
  int inline_m() const { return 1; }
  static int count;
  int field = 0;
  Foo& operator=(const Foo&);
private:
  struct Inner { int v; };
};
template <typename T> T tmax(T a, T b) { return a > b ? a : b; }
}
ns::Foo::Foo() {}
void ns::Foo::method(int a) {}
int& ref_fn() { static int x; return x; }
enum class Color { Red, Green };
using Alias = int;
template <typename T> struct Box { T value; };
Foo::~Foo() {}
`, `module ns
  class Foo
    constructor Foo
    method ~Foo
    method method
    method inline_m
    field count
    field field
    method operator=
    struct Inner
      field v
  function tmax
constructor Foo in Foo
method method in Foo
function ref_fn
enum Color
  constant Red
  constant Green
type Alias
struct Box
  field value
method ~Foo in Foo
`},

	{"a.java", `package com.example;
import java.util.List;
public class Foo<T> extends Bar implements Baz {
  public static final int MAX = 10;
  private String a, b;
  public Foo() {}
  public void method(int x) { int local = 1; }
  class Inner {}
  interface Callback { void call(); int CONST = 1; }
  enum Color { RED, GREEN; void m() {} }
  record Point(int x, int y) {}
  @interface Ann { String value(); }
}
`, `class Foo
  field MAX
  field a
  field b
  constructor Foo
  method method
  class Inner
  interface Callback
    method call
    constant CONST
  enum Color
    constant RED
    constant GREEN
    method m
  class Point
  interface Ann
    method value
`},

	{"a.cs", `using System;
namespace App.Core {
  public class Foo<T> : Bar, IBaz {
    public const int Max = 10;
    private int a, b;
    public string Name { get; set; }
    public event EventHandler Changed;
    public Foo() {}
    ~Foo() {}
    public void Method(int x) { var local = 1; }
    struct S { int v; }
  }
  interface IBaz { void Call(); int Prop { get; } }
  enum Color { Red, Green = 2 }
  record Point(int X, int Y);
  delegate void Handler(int x);
}
`, `module App.Core
  class Foo
    constant Max
    field a
    field b
    field Name
    field Changed
    constructor Foo
    method Method
    struct S
      field v
  interface IBaz
    method Call
    field Prop
  enum Color
    constant Red
    constant Green
  class Point
  type Handler
`},

	{"a.swift", `import Foundation
let globalConst = 1
var globalVar = 2
class Foo: Bar {
  var prop: Int = 0
  init() {}
  func method(a: Int) -> Int { let local = 1; return a }
  static func smethod() {}
}
struct Point { var x: Double; var y: Double }
enum Shape { case circle(Double), square; case empty }
protocol Drawable { func draw(); var name: String { get } }
extension Foo: Drawable { func draw() {} }
typealias Alias = Int
actor Counter { var n = 0 }
func topLevel() {}
`, `constant globalConst
variable globalVar
class Foo
  field prop
  constructor init
  method method
  method smethod
struct Point
  field x
  field y
enum Shape
  constant circle
  constant square
  constant empty
interface Drawable
  method draw
  field name
method draw in Foo
type Alias
class Counter
  field n
function topLevel
`},

	{"a.kt", `package com.example
const val MAX = 10
val top = 1
class Foo(val ctorProp: Int) : Bar() {
  val prop: Int = 0
  fun method(a: Int): Int { val local = 1; return a }
  inner class Inner
}
interface Drawable {
  fun draw()
}
enum class Color { RED, GREEN }
data class Point(val x: Int, val y: Int)
typealias Alias = Int
fun topLevel() {}
fun String.ext() {}
`, `constant MAX
variable top
class Foo
  field ctorProp
  field prop
  method method
  class Inner
interface Drawable
  method draw
enum Color
  constant RED
  constant GREEN
class Point
  field x
  field y
type Alias
function topLevel
function ext
`},

	{"a.rb", `require "x"
MAX = 10
module Outer
  class Foo < Bar
    CONST = 1
    attr_accessor :a
    def initialize(x); @x = x; end
    def method(a) = a
    def self.smethod; end
  end
  class Outer::Nested; end
end
def top_level; end
`, `constant MAX
module Outer
  class Foo
    constant CONST
    method initialize
    method method
    method smethod
  class Nested
function top_level
`},

	{"a.php", `<?php
namespace App\Models;
const TOP = 1;
function helper($a) { $local = 1; }
abstract class User extends Model {
    const STATUS = 'x';
    private ?string $name, $email;
    public function __construct(private int $id) {}
    public function getName(): string { return $this->name; }
}
interface Arrayable { public function toArray(): array; }
trait Greets { public function greet() {} }
enum Suit: string { case Hearts = 'H'; }
`, `module App\Models
constant TOP
function helper
class User
  constant STATUS
  field name
  field email
  method __construct
  method getName
interface Arrayable
  method toArray
class Greets
  method greet
enum Suit
  constant Hearts
`},

	{"a.sh", `#!/bin/bash
VAR=1
export EXP=2
function foo() { local x=1; }
bar() { echo; }
`, `variable VAR
variable EXP
function foo
function bar
`},

	{"a.lua", `local M = {}
local x = 1
function globalf(a) end
local function localf() end
function M.dotted() end
function M:method() end
M.assigned = function() end
local anon = function() end
return M
`, `variable M
variable x
function globalf
function localf
function dotted in M
method method in M
function assigned in M
function anon
`},
}

func TestOutline(t *testing.T) {
	for _, tt := range outlineTests {
		t.Run(tt.path, func(t *testing.T) {
			syms, hasError := outlineOf(t, tt.path, tt.src)
			if hasError {
				t.Error("parse error")
			}
			if got := render(syms); got != tt.want {
				t.Errorf("outline:\n%s\nwant:\n%s", got, tt.want)
			}
		})
	}
}

// Every language's query compiles and is tested above.
func TestEveryLanguageTested(t *testing.T) {
	tested := map[*language]bool{}
	for _, tt := range outlineTests {
		tested[languageFor(tt.path)] = true
	}
	for _, l := range languages {
		if l.lang != markdown && !tested[l.lang] {
			t.Errorf("%s has no outline test", l.lang.name)
		}
	}
}

func TestOutlineRanges(t *testing.T) {
	src := "package p\n\n// T is a type.\ntype T struct {\n\tName string\n}\n\nfunc (t *T) Get() string { return t.Name }\n"
	syms, _ := outlineOf(t, "x.go", src)
	if len(syms) != 2 {
		t.Fatalf("got %d symbols, want 2", len(syms))
	}
	typ, field, method := syms[0], syms[0].Children[0], syms[1]
	for _, c := range []struct {
		what      string
		got, want Range
	}{
		{"type name", typ.Selection, Range{Start: 32, End: 33, StartPos: Pos{3, 5}, EndPos: Pos{3, 6}}},
		{"type", typ.Range, Range{Start: 32, End: 57, StartPos: Pos{3, 5}, EndPos: Pos{5, 1}}},
		{"field name", field.Selection, Range{Start: 44, End: 48, StartPos: Pos{4, 1}, EndPos: Pos{4, 5}}},
		{"method name", method.Selection, Range{Start: 71, End: 74, StartPos: Pos{7, 12}, EndPos: Pos{7, 15}}},
		{"method", method.Range, Range{Start: 59, End: 101, StartPos: Pos{7, 0}, EndPos: Pos{7, 42}}},
	} {
		if c.got != c.want {
			t.Errorf("%s: got %+v, want %+v", c.what, c.got, c.want)
		}
	}
	if got := src[method.Selection.Start:method.Selection.End]; got != "Get" {
		t.Errorf("method selection is %q", got)
	}
}

func TestOutlineParseError(t *testing.T) {
	syms, hasError := outlineOf(t, "x.go", "package p\n\nfunc A() {}\n\nfunc B( {\n")
	if !hasError {
		t.Error("no parse error reported")
	}
	// Error recovery still finds what it can.
	if len(syms) == 0 || syms[0].Name != "A" {
		t.Errorf("outline: %s", render(syms))
	}
}

// ParseOutline reads a MyGo snapshot, edited since it was made: ranges are
// offsets in its text, which reads CRLF line endings as LF.
func TestParseOutline(t *testing.T) {
	buf := editor.NewBuffer("package p\r\n\r\nfunc A() {}\r\n")
	end := buf.Snapshot().Len()
	buf.Edit(editor.Edit{Start: end, End: end, Text: "\nfunc C() {\n}\n"})
	snap := buf.Snapshot()
	o, ok := ParseOutline("x.go", snap)
	if !ok || o.HasError || render(o.Symbols) != "function A\nfunction C\n" {
		t.Fatalf("ok %v, error %v, outline:\n%s", ok, o.HasError, render(o.Symbols))
	}
	if c := o.Symbols[1]; c.Selection.StartPos != (Pos{4, 5}) || snap.Slice(c.Range.Start, c.Range.End) != "func C() {\n}" {
		t.Errorf("C is at %+v", c.Range)
	}

	md, ok := ParseOutline("README.md", editor.NewBuffer("# A\n\ntext\n## B\n").Snapshot())
	if !ok || render(md.Symbols) != "heading A\n  heading B\n" {
		t.Errorf("Markdown outline:\n%s", render(md.Symbols))
	}

	if _, ok := ParseOutline("notes.txt", editor.NewBuffer("text").Snapshot()); ok {
		t.Error("an outline of a text file")
	}
}

func TestSupported(t *testing.T) {
	for path, want := range map[string]bool{
		"main.go": true, "App.TSX": true, "x.h": true, "README.md": true,
		"notes.txt": false, "Makefile": false, "go.mod": false,
	} {
		if got := Supported(path); got != want {
			t.Errorf("Supported(%q) = %v, want %v", path, got, want)
		}
	}
}
