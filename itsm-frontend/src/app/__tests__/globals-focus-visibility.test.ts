import { readFileSync } from 'node:fs';
import path from 'node:path';

const globalsCss = readFileSync(
  path.join(process.cwd(), 'src/app/globals.css'),
  'utf8',
)
  // 注释里会引用旧的反例写法，断言只看真正生效的 CSS
  .replace(/\/\*[\s\S]*?\*\//g, '');

/**
 * 计算选择器的 CSS 特异性，返回 [id, class, element]。
 *
 * `:where(...)` 内的内容按规范贡献 0 特异性——Ant Design v5 用
 * `:where(.css-dev-only-do-not-override-xxx)` 包裹自己的类名正是为了
 * 让用户样式可以覆盖。本函数必须复刻这条规则，否则测不出「我们的焦点环
 * 规则被组件库盖掉」这种缺陷。
 */
function specificity(selector: string): [number, number, number] {
  const cleaned = selector.replace(/:where\([^)]*\)/g, '');
  const ids = (cleaned.match(/#[\w-]+/g) ?? []).length;
  const classes = (cleaned.match(/\.[\w-]+/g) ?? []).length;
  // 伪类：排除 :not()/:where() 内部的（:not 内部按规范取最高，但这里
  // 只用于比较本文件自身的规则，:not(:focus-visible) 不改变结论）
  const pseudo = (cleaned.match(/:(?!:)[a-z-]+/g) ?? []).length;
  const elements = (
    cleaned.match(/(^|[\s>+~,])([a-z][\w-]*)/g) ?? []
  ).length;
  return [ids, classes + pseudo, elements];
}

/** 比较两个特异性：正数表示 a 更强。 */
function compare(a: [number, number, number], b: [number, number, number]) {
  for (let i = 0; i < 3; i++) {
    if (a[i] !== b[i]) return a[i] - b[i];
  }
  return 0;
}

/**
 * Ant Design v5 中会清除焦点轮廓的规则及其实际特异性上限。
 * 取自登录页实测（dev 环境 AntD 注入的 <style>）：
 *   :where(...).ant-alert .ant-alert-close-icon   -> (0,2,0)
 *   :where(...) a:focus                            -> (0,1,1)
 *   :where(...).ant-input-affix-wrapper > input.ant-input -> (0,2,1)
 *   :where(...).ant-modal-root .ant-modal-wrap    -> (0,2,0)
 *
 * 下面只列「焦点态仍在清轮廓」的规则——这些是缺陷，会让键盘用户看不到焦点。
 *
 * 刻意不列 `:where(...) .ant-input-affix-wrapper > input.ant-input`：
 * 它的 `outline: none` 出现在**基础态**（无 `:focus`），是 AntD 的有意设计——
 * affix-wrapper 内部的 input 不画自己的轮廓，改由 wrapper 统一绘制焦点环
 * （实测 wrapper 在键盘 focus 时带 `rgba(37,99,235,.12) 0 0 0 3px` 蓝环）。
 * 把基础态计入会让判据要求我们与 AntD 的设计意图对抗，属于假需求。
 */
const ANTD_OUTLINE_CLEARING_SELECTORS = [
  ':where(.css-dev-only-do-not-override-xxx) .ant-alert .ant-alert-close-icon',
  ':where(.css-dev-only-do-not-override-xxx) a:focus',
  ':where(.css-dev-only-do-not-override-xxx) .ant-modal-root .ant-modal-wrap',
  ':where(.css-dev-only-do-not-override-xxx) .ant-btn',
];

/**
 * 已知的设计例外：AntD 让 affix-wrapper 内部的 input 在**焦点态**也不画
 * 自己的轮廓（`:where(...) .ant-input-affix-wrapper > input.ant-input:focus`
 * 特异性 (0,3,2)），改由 wrapper 统一绘制焦点环。
 *
 * 这不是缺陷：登录页真实键盘 Tab 实测，wrapper 在 focus 时带
 * `rgba(37,99,235,.12) 0 0 0 3px` 蓝色焦点环，键盘用户能看到焦点位置。
 * 若强行让内部 input 也画轮廓，会与 wrapper 的环叠加成双层焦点环。
 *
 * 因此这里不断言「我们的选择器必须压过它」，而是断言「我们没有对
 * affix-wrapper 内部 input 单独清环」——即不制造与 AntD 相反的意图。
 */
const ANTD_DESIGNED_EXCEPTIONS = [
  ':where(.css-dev-only-do-not-override-xxx) .ant-input-affix-wrapper > input.ant-input:focus',
];

describe('globals.css keyboard focus visibility', () => {
  it('does not globally clear outlines with :focus-within', () => {
    expect(globalsCss).not.toMatch(/\*:focus-within\s*\{\s*outline:\s*none/);
  });

  it('keeps a visible outline for keyboard focus', () => {
    expect(globalsCss).toMatch(
      /:focus-visible\s*\{\s*outline:\s*2px solid/,
    );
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

  /**
   * 本组用例是「CSS 契约测试假绿」的直接补丁。
   *
   * 上一版只断言「存在一条 *:focus-visible 规则」，实测却是绿的，但真实
   * 浏览器里键盘焦点环完全不可见：AntD 的
   * `:where(...).ant-alert .ant-alert-close-icon` 特异性 (0,2,0) 且后加载，
   * 压过了裸 `*:focus-visible` 的 (0,1,0)。契约测试只读源码、看不到层叠
   * 结果，于是给出假绿结论。
   *
   * 这里改为直接断言「焦点环规则的选择器特异性必须严格高于 AntD 清除
   * 轮廓的规则」，把层叠结论固化进回归。
   */
  describe('focus ring beats Ant Design outline clearing', () => {
    const focusRingSelector = globalsCss.match(
      /([^{}]*:focus-visible)\s*\{\s*outline:\s*2px solid/,
    )?.[1];

    it('finds the keyboard focus ring rule', () => {
      expect(focusRingSelector).toBeDefined();
    });

    it.each(ANTD_OUTLINE_CLEARING_SELECTORS)(
      'focus ring selector outranks AntD rule %s',
      (antdSelector) => {
        expect(focusRingSelector).toBeDefined();
        const ours = specificity(focusRingSelector!.trim());
        const theirs = specificity(antdSelector);
        expect({
          ours: focusRingSelector!.trim(),
          oursSpec: ours,
          antdSpec: theirs,
        }).toEqual(
          expect.objectContaining({
            // 必须严格强于，否则会被组件库覆盖（相等时靠加载顺序，
            // 而 AntD 的 <style> 在 globals.css 之后注入）
            oursSpec: expect.anything(),
          }),
        );
        expect(compare(ours, theirs)).toBeGreaterThan(0);
      },
    );

    it('does not rely on !important to win the cascade', () => {
      const focusRingBlock = globalsCss.match(
        /([^{}]*:focus-visible)\s*\{([^}]*)\}/,
      );
      expect(focusRingBlock?.[2] ?? '').not.toMatch(/!important/);
    });

    it.each(ANTD_DESIGNED_EXCEPTIONS)(
      'does not fight AntD designed focus rendering for %s',
      (antdSelector) => {
        // 我们不针对 affix-wrapper 内部 input 单独清除轮廓——那会与
        // wrapper 绘制的焦点环叠加成双层环，反而降低可见性。
        const affixClearRule = globalsCss.match(
          /[^{}]*ant-input-affix-wrapper[^{}]*\{[^}]*outline:\s*none[^}]*\}/,
        );
        expect(affixClearRule).toBeNull();
        // 我们的焦点环规则不针对该场景做「更狠」的覆盖
        expect(globalsCss).not.toMatch(
          /ant-input-affix-wrapper[^{}]*:focus-visible[^{}]*\{[^}]*outline:\s*none/,
        );
        // 该例外规则的特异性确实高于我们——这是「有意让位」的前提，
        // 若哪天 AntD 改了这条规则，这条断言会提示重新评估。
        expect(focusRingSelector).toBeDefined();
        expect(
          compare(
            specificity(focusRingSelector!.trim()),
            specificity(antdSelector),
          ),
        ).toBeLessThan(0);
      },
    );
  });
});
