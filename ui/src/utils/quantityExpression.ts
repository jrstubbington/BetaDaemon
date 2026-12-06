/**
 * Safe arithmetic expression evaluator for meal/portion quantity inputs.
 *
 * Pure module: no React, no DOM, no network, and absolutely no `eval()` or
 * `new Function()`. A hand-written tokenizer feeds a bounded recursive-descent
 * parser over a tiny arithmetic grammar:
 *
 * ```text
 * expression := term (("+" | "-") term)*
 * term       := factor (("*" | "/") factor)*
 * factor     := "-" factor | primary        // unary minus supported
 * primary    := NUMBER | "(" expression ")"
 * NUMBER     := DIGIT+ ("." DIGIT*)? | "." DIGIT+
 * ```
 *
 * `evaluateQuantityExpression()` returns a finite number only when the whole
 * input is a valid expression with a strictly positive final result. Every
 * failure mode returns `null` — this function never throws.
 */

/** Hard input bounds so pathological input can never hang or blow the stack. */
const MAX_INPUT_LENGTH = 256;
const MAX_TOKENS = 128;
const MAX_PAREN_DEPTH = 16;

type TokenKind = 'number' | '+' | '-' | '*' | '/' | '(' | ')';

interface Token {
  kind: TokenKind;
  /** Numeric value for number tokens; unused otherwise. */
  value: number;
}

/** Adds two finite numbers, returning null on overflow to Infinity. */
function finiteAdd(a: number, b: number): number | null {
  const r = a + b;
  return Number.isFinite(r) ? r : null;
}

function finiteSub(a: number, b: number): number | null {
  const r = a - b;
  return Number.isFinite(r) ? r : null;
}

function finiteMul(a: number, b: number): number | null {
  const r = a * b;
  return Number.isFinite(r) ? r : null;
}

/** Divides, rejecting an exactly-zero denominator (including negative zero). */
function finiteDiv(a: number, b: number): number | null {
  if (b === 0) return null; // covers -0 too, since 0 === -0
  const r = a / b;
  return Number.isFinite(r) ? r : null;
}

const isDigit = (c: string) => c >= '0' && c <= '9';

/** True for the ASCII whitespace characters skipped between tokens. */
const isSkippable = (c: string) => c === ' ' || c === '\t' || c === '\n' || c === '\r' || c === '\f' || c === '\v';

/**
 * Tokenizes the whole input left to right. Returns null on any unknown
 * character, malformed decimal literal, non-finite numeric conversion, or
 * when the token count exceeds the bound. Whitespace separates tokens; it can
 * never join two numbers into one.
 */
function tokenize(input: string): Token[] | null {
  const tokens: Token[] = [];
  let i = 0;
  const n = input.length;
  while (i < n) {
    const c = input[i];
    if (isSkippable(c)) {
      i += 1;
      continue;
    }
    if (isDigit(c) || c === '.') {
      let j = i;
      while (j < n && isDigit(input[j])) j += 1;
      if (j < n && input[j] === '.') {
        j += 1;
        while (j < n && isDigit(input[j])) j += 1;
      }
      const text = input.slice(i, j);
      // A lone "." (no digits on either side) is malformed, as is "." alone.
      if (text === '.') return null;
      const value = Number(text);
      if (!Number.isFinite(value)) return null;
      tokens.push({ kind: 'number', value });
      i = j;
      continue;
    }
    switch (c) {
      case '+':
      case '-':
      case '*':
      case '/':
      case '(':
      case ')':
        tokens.push({ kind: c, value: 0 });
        i += 1;
        continue;
      default:
        // Unknown character: identifiers, commas, units, exponents, Unicode
        // fraction glyphs, member access, strings, etc. are all rejected.
        return null;
    }
  }
  if (tokens.length === 0 || tokens.length > MAX_TOKENS) return null;
  return tokens;
}

/** Shared-cursor recursive-descent parser. */
class Parser {
  private pos = 0;
  private readonly tokens: Token[];

  constructor(tokens: Token[]) {
    this.tokens = tokens;
  }

  private peek(): TokenKind | null {
    return this.pos < this.tokens.length ? this.tokens[this.pos].kind : null;
  }

  private next(): Token {
    const t = this.tokens[this.pos];
    this.pos += 1;
    return t;
  }

  /** expression := term (("+" | "-") term)* */
  parseExpression(depth: number): number | null {
    let left = this.parseTerm(depth);
    if (left === null) return null;
    for (;;) {
      const op = this.peek();
      if (op !== '+' && op !== '-') return left;
      this.next();
      const right = this.parseTerm(depth);
      if (right === null) return null;
      left = op === '+' ? finiteAdd(left, right) : finiteSub(left, right);
      if (left === null) return null;
    }
  }

  /** term := factor (("*" | "/") factor)* */
  private parseTerm(depth: number): number | null {
    let left = this.parseFactor(depth);
    if (left === null) return null;
    for (;;) {
      const op = this.peek();
      if (op !== '*' && op !== '/') return left;
      this.next();
      const right = this.parseFactor(depth);
      if (right === null) return null;
      left = op === '*' ? finiteMul(left, right) : finiteDiv(left, right);
      if (left === null) return null;
    }
  }

  /** factor := "-" factor | primary */
  private parseFactor(depth: number): number | null {
    if (this.peek() === '-') {
      this.next();
      const v = this.parseFactor(depth);
      if (v === null) return null;
      // Unary minus may produce negative intermediates (e.g. 1-(2-3)); only
      // the final result is checked for positivity.
      const r = -v;
      return Number.isFinite(r) ? r : null;
    }
    return this.parsePrimary(depth);
  }

  /** primary := NUMBER | "(" expression ")" */
  private parsePrimary(depth: number): number | null {
    const kind = this.peek();
    if (kind === 'number') {
      return this.next().value;
    }
    if (kind === '(') {
      if (depth >= MAX_PAREN_DEPTH) return null;
      this.next();
      const v = this.parseExpression(depth + 1);
      if (v === null) return null;
      if (this.peek() !== ')') return null;
      this.next();
      return v;
    }
    return null;
  }

  /** True when the whole token stream was consumed by the parse. */
  atEnd(): boolean {
    return this.pos === this.tokens.length;
  }
}

/**
 * Evaluates a quantity expression and returns the strictly positive, finite
 * result, or null for any invalid input. Never throws.
 *
 * Examples: `16/6` → 2.666…, `1.5*2` → 3, `0.5 + 0.25` → 0.75,
 * `(10+6)/2` → 8. Rejected (null): division by zero (`1/0`, `1/(2-2)`),
 * zero/negative final results (`2-2`, `1-2`), malformed input (`1+`, `1 2`,
 * `2(3)`, `1e3`, `NaN`, empty/whitespace-only strings), unknown characters,
 * and over-limit input (length > 256, > 128 tokens, nesting > 16).
 */
export function evaluateQuantityExpression(input: string): number | null {
  try {
    if (typeof input !== 'string') return null;
    if (input.length === 0 || input.length > MAX_INPUT_LENGTH) return null;
    const tokens = tokenize(input);
    if (tokens === null) return null;
    const parser = new Parser(tokens);
    const value = parser.parseExpression(0);
    if (value === null) return null;
    if (!parser.atEnd()) return null;
    // Final gate: finite and strictly positive. Negative or zero results
    // (including -0) are rejected without clamping or taking absolute values.
    if (!Number.isFinite(value) || value <= 0) return null;
    return value;
  } catch {
    // Defensive: this parser is total, but never let an exception escape.
    return null;
  }
}
