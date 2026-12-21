use std::io::{self, BufRead, Write};
use std::ops::Bound;
use std::str::FromStr;

use uv_pep440::Version;
use uv_pep508::MarkerTree;

struct P<'a> { s: &'a [u8], i: usize }

impl<'a> P<'a> {
    fn ws(&mut self) { while self.i < self.s.len() && self.s[self.i] == b' ' { self.i += 1; } }
    fn tok(&mut self) -> String {
        self.ws();
        let start = self.i;
        while self.i < self.s.len() && !matches!(self.s[self.i], b' ' | b'(' | b')') { self.i += 1; }
        String::from_utf8(self.s[start..self.i].to_vec()).unwrap()
    }
    fn string(&mut self) -> String {
        self.ws();
        assert_eq!(self.s[self.i], b'"');
        self.i += 1;
        let start = self.i;
        while self.s[self.i] != b'"' { self.i += 1; }
        let out = String::from_utf8(self.s[start..self.i].to_vec()).unwrap();
        self.i += 1;
        out
    }
    fn bound(&mut self) -> Bound<Version> {
        let t = self.tok();
        if t == "U" { return Bound::Unbounded; }
        let v = Version::from_str(&t[2..]).unwrap();
        if t.starts_with("I:") { Bound::Included(v) } else { Bound::Excluded(v) }
    }
    fn expr(&mut self) -> MarkerTree {
        self.ws();
        if self.s[self.i] == b'"' {
            let m = self.string();
            return MarkerTree::from_str(&m).unwrap();
        }
        assert_eq!(self.s[self.i], b'(');
        self.i += 1;
        let op = self.tok();
        let out = match op.as_str() {
            "true" => MarkerTree::TRUE,
            "false" => MarkerTree::FALSE,
            "and" => { let a = self.expr(); let b = self.expr(); a.and(b) }
            "or" => { let a = self.expr(); let b = self.expr(); a.or(b) }
            "not" => self.expr().negate(),
            "restrict" => { let a = self.expr(); let b = self.expr(); a.restrict(b) }
            "simp" => { let lo = self.bound(); let hi = self.bound(); let a = self.expr(); a.simplify_python_versions(lo.as_ref(), hi.as_ref()) }
            "cplx" => { let lo = self.bound(); let hi = self.bound(); let a = self.expr(); a.complexify_python_versions(lo.as_ref(), hi.as_ref()) }
            "noextras" => self.expr().without_extras(),
            _ => panic!("unknown op {op}"),
        };
        self.ws();
        assert_eq!(self.s[self.i], b')');
        self.i += 1;
        out
    }
}

fn main() {
    let stdin = io::stdin();
    let mut out = io::stdout().lock();
    for line in stdin.lock().lines() {
        let line = line.unwrap();
        if line.is_empty() { continue; }
        let (cmd, rest) = line.split_once(' ').unwrap();
        let mut p = P { s: rest.as_bytes(), i: 0 };
        match cmd {
            "show" => {
                let m = p.expr();
                writeln!(out, "{}", m.try_to_string().unwrap_or_else(|| "true".to_string())).unwrap();
            }
            "disjoint" => {
                let a = p.expr(); let b = p.expr();
                writeln!(out, "{}", a.is_disjoint(b)).unwrap();
            }
            _ => panic!("unknown cmd"),
        }
    }
}
