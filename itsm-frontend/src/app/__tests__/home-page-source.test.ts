import fs from 'node:fs';
import path from 'node:path';

describe('开源首页快速开始契约', () => {
  const source = fs.readFileSync(path.join(process.cwd(), 'src/app/page.tsx'), 'utf8');

  it('使用真实仓库目录和当前开发启动命令', () => {
    expect(source).toContain('$ cd itsm');
    expect(source).not.toContain('$ cp .env.dev.example .env');
    expect(source).toContain('$ make dev-start-docker');
    expect(source).not.toContain('$ cd tism');
  });

  it('首页和登录页都引导查看首次初始化配置，不展示固定密码', () => {
    const login = fs.readFileSync(path.join(process.cwd(), 'src/app/(auth)/login/page.tsx'), 'utf8');
    for (const page of [source, login]) {
      expect(page).toContain("process.env.NODE_ENV === 'development'");
      expect(page).not.toMatch(/admin123|dev12345678|process\.env\.ADMIN_PASSWORD/);
      expect(page).toContain('ADMIN_PASSWORD');
    }
  });

  it('生产管理员凭据口径与 README / prod compose 一致', () => {
    expect(source).toContain('.env.prod');
    expect(source).toContain('ADMIN_PASSWORD');
    expect(source).toContain('itsm-init');
    // bootstrap token 是可选流程且 prod 默认关闭，旧文案把它写成生产默认模型，与实测相反。
    expect(source).not.toContain('生产部署使用一次性 bootstrap token');
    expect(source).not.toContain('不提供默认密码');
  });
});
