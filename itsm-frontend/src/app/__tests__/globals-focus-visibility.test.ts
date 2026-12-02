import { readFileSync } from 'node:fs';
import path from 'node:path';

const globalsCss = readFileSync(
  path.join(process.cwd(), 'src/app/globals.css'),
  'utf8',
)
  // 注释里会引用旧的反例写法，断言只看真正生效的 CSS
  .replace(/\/\*[\s\S]*?\*\//g, '');

describe('globals.css keyboard focus visibility', () => {
  it('does not globally clear outlines with :focus-within', () => {
    expect(globalsCss).not.toMatch(/\*:focus-within\s*\{\s*outline:\s*none/);
  });

  it('keeps a visible outline for keyboard focus', () => {
    expect(globalsCss).toMatch(/\*:focus-visible\s*\{\s*outline:\s*2px solid/);
  });

  it('suppresses focus rings only for non-keyboard focus', () => {
    expect(globalsCss).toMatch(
      /\*:focus:not\(:focus-visible\)\s*\{\s*outline:\s*none/,
    );
    expect(globalsCss).not.toMatch(/\n\s*\*:focus\s*\{/);
  });

  it('does not strip rings inside the keyboard-nav mode', () => {
    const keyboardNavBlock = globalsCss.match(
      /\.keyboard-nav\s*\{([\s\S]*?)\n\}/,
    );
    expect(keyboardNavBlock).not.toBeNull();
    expect(keyboardNavBlock?.[1]).not.toMatch(/\*:focus\s*\{/);
  });
});
