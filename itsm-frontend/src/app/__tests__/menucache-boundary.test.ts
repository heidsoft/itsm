/**
 * 菜单缓存失效桥挂载点守卫
 *
 * useInvalidateUserMenus() 监听 MENUS_UPDATED_EVENT 并 invalidate USER_MENUS_KEY，
 * 但它必须被某个常驻组件挂载才生效。挂载点有两条硬约束，与 RecentVisitTracker 同理：
 *
 *   QA-001（P1）：必须位于根布局 <QueryProvider> 子树内 —— useInvalidateUserMenus
 *     内部调用 useQueryClient()，放在 Provider 之外会在 SSG 预渲染期抛
 *     "No QueryClient set"，整体构建失败；增量缓存构建会掩盖，全新构建才暴露。
 *
 *   QA-004（P3）：必须只在认证后的 (main) 布局渲染。挂在全局根布局时，
 *     未登录页也会注册事件监听并 invalidate 菜单缓存，属无意义的副作用。
 *
 * 结论：唯一正确挂载点是 (main) 布局的 ready 态子树（在三态提前 return 之后）。
 *
 * 反向验证：把桥放回根布局，或从 (main) 布局删除，本套件必须转红。
 * 剥注释后扫描，避免把说明文字里的组件名算作真实挂载。
 */
import fs from 'node:fs';
import path from 'node:path';

const srcRoot = path.join(process.cwd(), 'src');
const rootLayout = path.join(srcRoot, 'app', 'layout.tsx');
const mainLayout = path.join(srcRoot, 'app', '(main)', 'layout.tsx');

/** 去掉 // 与 /* *\/ 注释，避免注释中的组件名造成假绿/假红 */
function stripComments(source: string): string {
  return source
    .replace(/\/\*[\s\S]*?\*\//g, '')
    .replace(/(^|[^:])\/\/.*$/gm, '$1');
}

const bridgeMount = /<MenuCacheInvalidationBridge\s*\/?>/;

describe('菜单缓存失效桥挂载点边界', () => {
  const rootSrc = stripComments(fs.readFileSync(rootLayout, 'utf8'));
  const mainSrc = stripComments(fs.readFileSync(mainLayout, 'utf8'));

  it('根布局不得挂载 MenuCacheInvalidationBridge（未认证态无意义副作用）', () => {
    expect(bridgeMount.test(rootSrc)).toBe(false);
  });

  it('(main) 认证布局必须挂载 MenuCacheInvalidationBridge', () => {
    expect(bridgeMount.test(mainSrc)).toBe(true);
  });

  it('挂载点必须位于 ready 态 return 之后（anonymous/unavailable 三态提前 return 之后）', () => {
    const mountIdx = mainSrc.search(bridgeMount);
    const anonymousReturn = mainSrc.indexOf("sessionView === 'anonymous'");
    const unavailableReturn = mainSrc.indexOf("sessionView === 'unavailable'");

    expect(mountIdx).toBeGreaterThan(-1);
    expect(mountIdx).toBeGreaterThan(anonymousReturn);
    expect(mountIdx).toBeGreaterThan(unavailableReturn);
  });

  it('根布局仍保留 QueryProvider 包裹 children（桥位于其子树内）', () => {
    expect(rootSrc).toMatch(/<QueryProvider>[\s\S]*?\{children\}[\s\S]*?<\/QueryProvider>/);
  });

  /**
   * 反向验证（测试图可区分性）：把修复前的错误源码喂给判据，必须判为违规。
   */
  it('反向验证：从 (main) 布局删除桥，应被判违规', () => {
    const buggyMain = stripComments(mainSrc.replace(bridgeMount, ''));
    expect(bridgeMount.test(buggyMain)).toBe(false);
  });
});
