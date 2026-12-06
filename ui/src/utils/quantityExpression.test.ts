import { describe, expect, it } from 'vitest';
import { evaluateQuantityExpression } from './quantityExpression';

describe('evaluateQuantityExpression — valid expressions', () => {
  it('evaluates plain integers and decimals', () => {
    expect(evaluateQuantityExpression('1')).toBe(1);
    expect(evaluateQuantityExpression('16')).toBe(16);
    expect(evaluateQuantityExpression('1.5')).toBe(1.5);
    expect(evaluateQuantityExpression('0.75')).toBe(0.75);
  });

  it('accepts leading-dot and trailing-dot decimals', () => {
    expect(evaluateQuantityExpression('.5')).toBe(0.5);
    expect(evaluateQuantityExpression('1.')).toBe(1);
  });

  it('evaluates the spec examples', () => {
    expect(evaluateQuantityExpression('16/6')).toBeCloseTo(2.6667, 3);
    expect(evaluateQuantityExpression('1.5*2')).toBe(3);
    expect(evaluateQuantityExpression('0.5 + 0.25')).toBe(0.75);
  });

  it('supports fractions used as meal quantities', () => {
    expect(evaluateQuantityExpression('1/2')).toBe(0.5);
    expect(evaluateQuantityExpression('1+1/2')).toBe(1.5);
  });

  it('applies ordinary precedence and left associativity', () => {
    expect(evaluateQuantityExpression('2+3*4')).toBe(14);
    expect(evaluateQuantityExpression('(2+3)*4')).toBe(20);
    expect(evaluateQuantityExpression('8/4/2')).toBe(1);
    expect(evaluateQuantityExpression('(10+6)/2')).toBe(8);
  });

  it('supports parentheses and nested grouping', () => {
    expect(evaluateQuantityExpression('((1+2))*(3)')).toBe(9);
    expect(evaluateQuantityExpression('2*(1+(3*(1+1)))')).toBe(14);
  });

  it('allows negative intermediate results when the final result is positive', () => {
    expect(evaluateQuantityExpression('1-(2-3)')).toBe(2);
    expect(evaluateQuantityExpression('(1-2)+3')).toBe(2);
  });

  it('supports unary minus', () => {
    expect(evaluateQuantityExpression('-1+2')).toBe(1);
    expect(evaluateQuantityExpression('1--2')).toBe(3);
    expect(evaluateQuantityExpression('-(1-3)')).toBe(2);
  });

  it('skips ASCII whitespace between tokens', () => {
    expect(evaluateQuantityExpression('  1 +\t2 ')).toBe(3);
    expect(evaluateQuantityExpression('\n3\n')).toBe(3);
  });

  it('accepts input up to the nesting depth bound', () => {
    expect(evaluateQuantityExpression('('.repeat(16) + '1' + ')'.repeat(16))).toBe(1);
  });
});

describe('evaluateQuantityExpression — rejection rules', () => {
  it('rejects zero and negative final results', () => {
    expect(evaluateQuantityExpression('2-2')).toBeNull();
    expect(evaluateQuantityExpression('1-2')).toBeNull();
    expect(evaluateQuantityExpression('-1')).toBeNull();
    expect(evaluateQuantityExpression('0')).toBeNull();
    expect(evaluateQuantityExpression('0*5')).toBeNull();
  });

  it('rejects division by zero, including parenthesized and negative zero', () => {
    expect(evaluateQuantityExpression('1/0')).toBeNull();
    expect(evaluateQuantityExpression('1/(2-2)')).toBeNull();
    expect(evaluateQuantityExpression('5/(1-1)')).toBeNull();
    expect(evaluateQuantityExpression('1/(0-0)')).toBeNull();
  });

  it('rejects empty, whitespace-only, and malformed input', () => {
    expect(evaluateQuantityExpression('')).toBeNull();
    expect(evaluateQuantityExpression('   ')).toBeNull();
    expect(evaluateQuantityExpression('1+')).toBeNull();
    expect(evaluateQuantityExpression('+1')).toBeNull();
    expect(evaluateQuantityExpression('*2')).toBeNull();
    expect(evaluateQuantityExpression('()')).toBeNull();
    expect(evaluateQuantityExpression('(1+2')).toBeNull();
    expect(evaluateQuantityExpression('1+2)')).toBeNull();
    expect(evaluateQuantityExpression('1 2')).toBeNull();
  });

  it('rejects malformed decimal literals', () => {
    expect(evaluateQuantityExpression('1..2')).toBeNull();
    expect(evaluateQuantityExpression('.')).toBeNull();
    expect(evaluateQuantityExpression('1.2.3')).toBeNull();
  });

  it('rejects exponent, comma, hex, and identifier forms', () => {
    expect(evaluateQuantityExpression('1e3')).toBeNull();
    expect(evaluateQuantityExpression('1E3')).toBeNull();
    expect(evaluateQuantityExpression('1,5')).toBeNull();
    expect(evaluateQuantityExpression('0x10')).toBeNull();
    expect(evaluateQuantityExpression('NaN')).toBeNull();
    expect(evaluateQuantityExpression('Infinity')).toBeNull();
  });

  it('rejects implicit multiplication and adjacent operators', () => {
    expect(evaluateQuantityExpression('2(3)')).toBeNull();
    expect(evaluateQuantityExpression('(1)(2)')).toBeNull();
    expect(evaluateQuantityExpression('1*/2')).toBeNull();
  });

  it('rejects units, unicode fractions, and script-like input', () => {
    expect(evaluateQuantityExpression('2 cups')).toBeNull();
    expect(evaluateQuantityExpression('½')).toBeNull();
    expect(evaluateQuantityExpression('alert(1)')).toBeNull();
    expect(evaluateQuantityExpression('window.foo')).toBeNull();
    expect(evaluateQuantityExpression('1;2')).toBeNull();
    expect(evaluateQuantityExpression('"1+1"')).toBeNull();
  });

  it('enforces the input-length, token, and depth bounds', () => {
    expect(evaluateQuantityExpression('1'.repeat(257))).toBeNull();
    // 65 numbers joined by '+' = 129 tokens, one over the 128-token bound.
    const tooManyTokens = '1'.repeat(65).split('').join('+');
    expect(evaluateQuantityExpression(tooManyTokens)).toBeNull();
    // 64 numbers joined by '+' = 127 tokens, still within the bound.
    const maxTokens = '1'.repeat(64).split('').join('+');
    expect(evaluateQuantityExpression(maxTokens)).toBe(64);
    expect(evaluateQuantityExpression('('.repeat(17) + '1' + ')'.repeat(17))).toBeNull();
  });

  it('never throws on hostile input', () => {
    const hostile = [
      '', '  ', 'constructor', '__proto__', '1e999', '-(-(-1))', '9'.repeat(300),
      '(/)', '*/', ')(', '.', '1..', 'e', 'E1', '1e', 'undefined', 'null', 'true',
    ];
    for (const input of hostile) {
      expect(() => evaluateQuantityExpression(input)).not.toThrow();
      expect(evaluateQuantityExpression(input)).toBeNull();
    }
  });
});
