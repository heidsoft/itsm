import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { App } from 'antd';

import InstallationsPage from '../page';
import marketplaceService from '@/lib/services/marketplace-service';
import connectorService from '@/lib/services/connector-service';
import type { MarketplaceDependencyReport, TenantInstallation } from '@/lib/services/marketplace-service';

jest.mock('@/lib/api/http-client', () => ({
  httpClient: { get: jest.fn() },
  serverErrorMessage: (error: unknown, fallback: string) =>
    error instanceof Error ? error.message : fallback,
}));

jest.mock('@/lib/services/marketplace-service', () => ({
  __esModule: true,
  default: {
    listInstallations: jest.fn(),
    dependencyStatus: jest.fn(),
    upgradeItem: jest.fn(),
    setAutoUpgrade: jest.fn(),
    uninstallItem: jest.fn(),
    updateInstallationConfig: jest.fn(),
  },
}));

jest.mock('@/lib/services/connector-service', () => ({
  __esModule: true,
  default: { configs: jest.fn() },
}));

const mockedListItemVersions = jest.fn();
jest.mock('@/lib/api/marketplace-catalog-api', () => ({
  listItemVersions: (...args: unknown[]) => mockedListItemVersions(...args),
}));

const mockHasPermission = jest.fn();
jest.mock('@/lib/hooks/use-permissions', () => ({
  usePermissions: () => ({ hasPermission: mockHasPermission }),
}));

jest.mock('@/lib/hooks/useCapabilities', () => ({
  useCapabilities: () => ({ allows: () => true, find: () => undefined }),
}));

const mockedService = marketplaceService as jest.Mocked<typeof marketplaceService>;
const mockedConnector = connectorService as jest.Mocked<typeof connectorService>;

// 商品展示字段来自安装列表的扁平 DTO；edges 形态在服务端契约里不存在。
const skillInstallation: TenantInstallation = {
  id: 10,
  tenantId: 1,
  itemId: 5,
  installedVersion: '1.0.0',
  status: 'active',
  autoUpgrade: true,
  installedAt: '2026-10-01T00:00:00Z',
  itemName: 'triage-skill',
  itemTitle: '智能分诊技能',
  itemDescription: '按标题自动分诊',
  itemType: 'skill',
  deliverable: true,
  latestVersion: '1.1.0',
  upgradeAvailable: true,
};

const cleanReport: MarketplaceDependencyReport = {
  tenantId: 1,
  checkedAt: '2026-11-03T00:00:00Z',
  total: 1,
  satisfied: 1,
  unsatisfied: 0,
  declarationMissing: 0,
  findings: [],
};

function renderPage() {
  return render(
    <App>
      <InstallationsPage />
    </App>,
  );
}

beforeEach(() => {
  jest.clearAllMocks();
  mockHasPermission.mockReturnValue(true);
  mockedConnector.configs.mockResolvedValue([]);
  mockedService.dependencyStatus.mockResolvedValue(cleanReport);
  mockedService.listInstallations.mockResolvedValue([skillInstallation]);
  mockedListItemVersions.mockResolvedValue([
    { version: '1.1.0', status: 'published', downloadCount: 0, releasedAt: '2026-11-01T00:00:00Z', createdAt: '2026-11-01T00:00:00Z', updatedAt: '2026-11-01T00:00:00Z' },
    { version: '1.0.0', status: 'published', downloadCount: 0, releasedAt: '2026-10-01T00:00:00Z', createdAt: '2026-10-01T00:00:00Z', updatedAt: '2026-10-01T00:00:00Z' },
    { version: '0.9.0', status: 'published', downloadCount: 0, releasedAt: '2026-09-01T00:00:00Z', createdAt: '2026-09-01T00:00:00Z', updatedAt: '2026-09-01T00:00:00Z' },
  ]);
});

describe('我的应用页读取扁平安装 DTO', () => {
  it('卡片用 itemTitle/描述/目录最新版本渲染，而不是「应用 #id」', async () => {
    renderPage();

    expect(await screen.findByText('智能分诊技能')).toBeInTheDocument();
    expect(screen.getByText('按标题自动分诊')).toBeInTheDocument();
    expect(screen.queryByText(/^应用 #/)).toBeNull();
    expect(screen.getByText('目录最新版本')).toBeInTheDocument();
    expect(screen.getByText('v1.1.0')).toBeInTheDocument();
  });

  it('技能不显示「配置」入口：技能没有租户级配置面，后端会拒绝该请求', async () => {
    renderPage();

    await screen.findByText('智能分诊技能');
    expect(screen.queryByRole('button', { name: '配置' })).toBeNull();
  });

  it('搜索按标题命中真实字段（此前读 edges 时任何关键词都查不到）', async () => {
    renderPage();

    await screen.findByText('智能分诊技能');
    fireEvent.change(screen.getByPlaceholderText('搜索应用名称或描述...'), {
      target: { value: '分诊' },
    });
    await waitFor(() => expect(screen.queryByText('没有找到匹配的应用')).toBeNull());
    expect(screen.getByText('智能分诊技能')).toBeInTheDocument();
  });
});

const wecomInstallation: TenantInstallation = {
  ...skillInstallation,
  id: 11,
  itemId: 6,
  itemName: 'wecom-connector',
  itemTitle: '企业微信连接器',
  itemDescription: '企业微信应用消息与回调',
  itemType: 'connector',
  status: 'failed',
  errorMessage: 'wecom: credentials.corp_id and corp_secret are required',
  config: {
    credentials: { corpId: 'ww_old', corpSecret: '***', encodingAesKey: '***' },
    settings: { region: 'cn' },
  },
};

const feishuInstallation: TenantInstallation = {
  ...skillInstallation,
  id: 12,
  itemId: 7,
  itemName: 'feishu-connector',
  itemTitle: '飞书连接器',
  itemDescription: '飞书应用消息',
  itemType: 'connector',
  status: 'failed',
  errorMessage: 'feishu: credentials.app_id and app_secret are required',
  config: {
    credentials: { appId: 'cli_old', appSecret: '***' },
    settings: { region: 'cn' },
  },
};

const pendingWecomInstallation: TenantInstallation = {
  ...wecomInstallation,
  missingCredentials: ['corp_id', 'corp_secret'],
};

describe('缺凭据按待配置呈现，真故障仍按运行失败呈现', () => {
  it('缺必填凭据显示琥珀色待配置与可行动提示，不回显原始报错', async () => {
    mockedService.listInstallations.mockResolvedValue([pendingWecomInstallation]);
    renderPage();

    await screen.findByText('企业微信连接器');
    expect(screen.getByText('待配置')).toBeInTheDocument();
    expect(screen.queryByText('运行失败')).toBeNull();
    expect(
      screen.getByText(/缺少必填凭据：企业 ID（Corp ID）、应用 Secret（Corp Secret）/),
    ).toBeInTheDocument();
    expect(screen.queryByText(/credentials\.corp_id and corp_secret are required/)).toBeNull();
    expect(screen.getByRole('button', { name: '配置' })).toBeInTheDocument();
  });

  it('凭据齐备但真失败时仍显示运行失败与原始原因', async () => {
    mockedService.listInstallations.mockResolvedValue([wecomInstallation]);
    renderPage();

    await screen.findByText('企业微信连接器');
    expect(screen.getByText('运行失败')).toBeInTheDocument();
    expect(screen.getByText(wecomInstallation.errorMessage ?? '')).toBeInTheDocument();
    expect(screen.queryByText('待配置')).toBeNull();
  });
});

describe('连接器配置面按 provider 生成字段', () => {
  it('企业微信显示企业 ID/Corp Secret/EncodingAESKey，保存不再写飞书字段', async () => {
    mockedService.listInstallations.mockResolvedValue([wecomInstallation]);
    mockedService.updateInstallationConfig.mockResolvedValue({
      ...wecomInstallation,
      status: 'active',
      errorMessage: '',
    });
    renderPage();

    await screen.findByText('企业微信连接器');
    fireEvent.click(screen.getByRole('button', { name: '配置' }));

    expect(await screen.findByLabelText('企业 ID（Corp ID）')).toHaveValue('ww_old');
    expect(screen.getByLabelText('回调 EncodingAESKey')).toHaveValue('***');
    expect(screen.queryByLabelText('App ID')).toBeNull();

    fireEvent.change(screen.getByLabelText('企业 ID（Corp ID）'), { target: { value: 'ww_new' } });
    fireEvent.change(screen.getByLabelText('应用 Secret（Corp Secret）'), {
      target: { value: 'new-secret' },
    });
    fireEvent.click(screen.getByRole('button', { name: /保存配置/ }));

    await waitFor(() => expect(mockedService.updateInstallationConfig).toHaveBeenCalledTimes(1));
    const [itemId, payload] = mockedService.updateInstallationConfig.mock.calls[0];
    expect(itemId).toBe(6);
    const credentials = (payload as { credentials: Record<string, unknown> }).credentials;
    expect(credentials).toMatchObject({
      corpId: 'ww_new',
      corpSecret: 'new-secret',
      encodingAesKey: '***',
    });
    expect(credentials).not.toHaveProperty('appId');
    expect(credentials).not.toHaveProperty('appSecret');
  });

  it('飞书仍是 App ID/App Secret，且不混入企业微信字段', async () => {
    mockedService.listInstallations.mockResolvedValue([feishuInstallation]);
    mockedService.updateInstallationConfig.mockResolvedValue({
      ...feishuInstallation,
      status: 'active',
      errorMessage: '',
    });
    renderPage();

    await screen.findByText('飞书连接器');
    fireEvent.click(screen.getByRole('button', { name: '配置' }));

    expect(await screen.findByLabelText('App ID')).toHaveValue('cli_old');
    expect(screen.queryByLabelText('企业 ID（Corp ID）')).toBeNull();

    fireEvent.change(screen.getByLabelText('App Secret'), { target: { value: 'new-app-secret' } });
    fireEvent.click(screen.getByRole('button', { name: /保存配置/ }));

    await waitFor(() => expect(mockedService.updateInstallationConfig).toHaveBeenCalledTimes(1));
    const credentials = (
      mockedService.updateInstallationConfig.mock.calls[0][1] as { credentials: Record<string, unknown> }
    ).credentials;
    expect(credentials).toMatchObject({ appId: 'cli_old', appSecret: 'new-app-secret' });
    expect(credentials).not.toHaveProperty('corpId');
    expect(credentials).not.toHaveProperty('encodingAesKey');
  });

  it('清空掩码字段不会把真实密钥写成空串', async () => {
    mockedService.listInstallations.mockResolvedValue([wecomInstallation]);
    mockedService.updateInstallationConfig.mockResolvedValue(wecomInstallation);
    renderPage();

    await screen.findByText('企业微信连接器');
    fireEvent.click(screen.getByRole('button', { name: '配置' }));
    fireEvent.change(await screen.findByLabelText('回调 EncodingAESKey'), {
      target: { value: '' },
    });
    fireEvent.click(screen.getByRole('button', { name: /保存配置/ }));

    await waitFor(() => expect(mockedService.updateInstallationConfig).toHaveBeenCalledTimes(1));
    const credentials = (
      mockedService.updateInstallationConfig.mock.calls[0][1] as { credentials: Record<string, unknown> }
    ).credentials;
    expect(credentials.encodingAesKey).toBe('***');
  });
});

describe('升级与自动升级', () => {
  it('upgradeAvailable=true 时打开升级弹窗，确认后调用 items/:id/upgrade 并就地更新版本号', async () => {
    const upgraded = { ...skillInstallation, installedVersion: '1.1.0', upgradeAvailable: false };
    mockedService.upgradeItem.mockResolvedValue(upgraded);
    renderPage();

    const button = await screen.findByRole('button', { name: '升级到 v1.1.0' });
    fireEvent.click(button);

    // 二次确认必须先出现，且写明从哪个版本到哪个版本（换版本会重载运行态）。
    expect(await screen.findByText(/升级 \/ 回滚/)).toBeInTheDocument();
    await waitFor(() => expect(screen.getAllByText('v1.0.0').length).toBeGreaterThan(0));

    fireEvent.click(screen.getByRole('button', { name: '确认执行' }));

    await waitFor(() => expect(mockedService.upgradeItem).toHaveBeenCalledWith(5, '1.1.0'));
    // 升完之后「已安装版本」与「目录最新版本」同为 1.1.0，两处都要一致。
    await waitFor(() => expect(screen.getAllByText('v1.1.0')).toHaveLength(2));
    expect(screen.queryByRole('button', { name: '升级到 v1.1.0' })).toBeNull();
    // 换版本会重新过依赖闸门，报告要随之刷新。
    expect(mockedService.dependencyStatus).toHaveBeenCalledTimes(2);
  });

  it('可指名更旧的已发布版本实现回滚（后端 upgrade 支持 targetVersion）', async () => {
    const rolledBack = { ...skillInstallation, installedVersion: '0.9.0', upgradeAvailable: true };
    mockedService.upgradeItem.mockResolvedValue(rolledBack);
    renderPage();

    fireEvent.click(await screen.findByRole('button', { name: '升级到 v1.1.0' }));
    await screen.findByText(/升级 \/ 回滚/);

    // 选一个比当前更旧的版本 → 必须带 targetVersion 发给后端。
    // 弹窗内的目标版本下拉（页面上还有筛选用的 combobox，必须限定在弹窗内取）。
    const dialog = await screen.findByRole('dialog');
    fireEvent.mouseDown(within(dialog).getByRole('combobox'));
    // antd Select 的 popup 挂在 body 下；选项没有 title 属性，按文本匹配。
    const olderOption = await waitFor(() => {
      const opt = Array.from(document.querySelectorAll('.ant-select-item-option')).find(
        el => el.textContent?.trim().startsWith('v0.9.0'),
      );
      if (!opt) throw new Error('option not rendered');
      return opt as HTMLElement;
    });
    fireEvent.click(olderOption);
    fireEvent.click(screen.getByRole('button', { name: '确认执行' }));

    await waitFor(() => expect(mockedService.upgradeItem).toHaveBeenCalledWith(5, '0.9.0'));
  });

  // 反向锁：门控曾写成 `upgradeAvailable || upgradeVersions.length > 0`，而版本清单
  // 只有点开这个按钮才会填充 —— 已安装=最新版时按钮永不出现，回滚入口恰好消失。
  // 夹具固定 upgradeAvailable=true 掩盖了它，这里必须固定 false 才能验出修复。
  it('已安装=最新版时仍可用「升级/回滚」入口退回旧版本', async () => {
    const upToDate = {
      ...skillInstallation,
      installedVersion: '1.1.0',
      latestVersion: '1.1.0',
      upgradeAvailable: false,
    };
    mockedService.listInstallations.mockResolvedValue([upToDate]);
    mockedService.upgradeItem.mockResolvedValue({ ...upToDate, installedVersion: '1.0.0' });
    renderPage();

    fireEvent.click(await screen.findByRole('button', { name: '升级/回滚' }));
    const dialog = await screen.findByRole('dialog');

    // 默认目标必须是「确实不同的版本」：若仍是已装的 1.1.0，确认执行等于原地重装。
    await waitFor(() => expect(within(dialog).getByText(/将从/)).toHaveTextContent('v1.0.0'));
    fireEvent.click(screen.getByRole('button', { name: '确认执行' }));

    await waitFor(() => expect(mockedService.upgradeItem).toHaveBeenCalledWith(5, '1.0.0'));
  });

  it('只有当前一个已发布版本时明说无可用目标并禁用确认', async () => {
    mockedService.listInstallations.mockResolvedValue([
      { ...skillInstallation, installedVersion: '1.1.0', latestVersion: '1.1.0', upgradeAvailable: false },
    ]);
    mockedListItemVersions.mockResolvedValue([
      { version: '1.1.0', status: 'published', downloadCount: 0, releasedAt: '2026-11-01T00:00:00Z', createdAt: '2026-11-01T00:00:00Z', updatedAt: '2026-11-01T00:00:00Z' },
    ]);
    renderPage();

    fireEvent.click(await screen.findByRole('button', { name: '升级/回滚' }));
    const dialog = await screen.findByRole('dialog');

    expect(await within(dialog).findByText(/暂无可升级或回滚的目标版本/)).toBeInTheDocument();
    expect(screen.getByRole('button', { name: '确认执行' })).toBeDisabled();
    expect(mockedService.upgradeItem).not.toHaveBeenCalled();
  });

  it('版本清单加载失败时给出原因并禁用确认，不静默执行同版本升级', async () => {
    mockedService.listInstallations.mockResolvedValue([
      { ...skillInstallation, installedVersion: '1.1.0', latestVersion: '1.1.0', upgradeAvailable: false },
    ]);
    mockedListItemVersions.mockRejectedValue(new Error('版本服务不可用'));
    renderPage();

    fireEvent.click(await screen.findByRole('button', { name: '升级/回滚' }));
    const dialog = await screen.findByRole('dialog');

    expect(await within(dialog).findByText(/版本清单加载失败/)).toBeInTheDocument();
    expect(screen.getByRole('button', { name: '确认执行' })).toBeDisabled();
    expect(mockedService.upgradeItem).not.toHaveBeenCalled();
  });

  it('自动升级按钮按当前状态显示并把取反后的布尔发给后端', async () => {
    mockedService.setAutoUpgrade.mockResolvedValue({ ...skillInstallation, autoUpgrade: false });
    renderPage();

    const button = await screen.findByRole('button', { name: '自动升级：开' });
    fireEvent.click(button);

    await waitFor(() => expect(mockedService.setAutoUpgrade).toHaveBeenCalledWith(5, false));
    await waitFor(() => expect(screen.getByRole('button', { name: '自动升级：关' })).toBeInTheDocument());
  });

  it('升级失败时展示后端原因（409 会说升级未完成、仍在旧版本）', async () => {
    mockedService.upgradeItem.mockRejectedValue(new Error('升级未完成，仍在使用当前版本'));
    renderPage();

    fireEvent.click(await screen.findByRole('button', { name: '升级到 v1.1.0' }));
    fireEvent.click(await screen.findByRole('button', { name: '确认执行' }));

    expect(await screen.findByText('升级未完成，仍在使用当前版本')).toBeInTheDocument();
    expect(screen.getAllByText('v1.0.0').length).toBeGreaterThan(0);
  });
});

describe('依赖对齐视图', () => {
  it('有缺口时列出三态计数与逐条明细', async () => {
    mockedService.dependencyStatus.mockResolvedValue({
      ...cleanReport,
      satisfied: 0,
      unsatisfied: 1,
      findings: [
        {
          itemId: 5,
          itemName: 'triage-skill',
          itemTitle: '智能分诊技能',
          itemType: 'skill',
          status: 'unsatisfied',
          installedVersion: '1.0.0',
          installationStatus: 'active',
          problems: ['缺少前置组件 base-skill（>=1.0.0）'],
        },
      ],
    });
    renderPage();

    expect(await screen.findByText(/1 个前置未满足/)).toBeInTheDocument();
    expect(screen.getByText('缺少前置组件 base-skill（>=1.0.0）')).toBeInTheDocument();
  });

  it('查询失败时说明「暂不可查」，不得显示成依赖健康', async () => {
    mockedService.dependencyStatus.mockRejectedValue(new Error('依赖服务不可用'));
    renderPage();

    expect(await screen.findByText(/依赖对齐状态暂不可查：依赖服务不可用/)).toBeInTheDocument();
  });

  it('全部对齐时不打扰用户', async () => {
    renderPage();

    await screen.findByText('智能分诊技能');
    expect(screen.queryByText(/前置未满足/)).toBeNull();
  });
});
