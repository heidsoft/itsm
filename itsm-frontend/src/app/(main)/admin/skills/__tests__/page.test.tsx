import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { App } from 'antd';
import SkillsAdminPage from '../page';
import skillApi from '@/lib/api/skill-api';

jest.mock('@/lib/api/skill-api', () => ({
  __esModule: true,
  default: {
    list: jest.fn(),
    promote: jest.fn(),
    disable: jest.fn(),
  },
}));

jest.mock('@/app/components/PageContainer', () => ({
  PageContainer: ({ children }: { children: React.ReactNode }) => <>{children}</>,
}));

const mockedApi = skillApi as jest.Mocked<typeof skillApi>;

describe('SkillsAdminPage', () => {
  beforeEach(() => {
    jest.clearAllMocks();
    mockedApi.list.mockResolvedValue({
      items: [
        {
          code: 'triage_classifier',
          name: 'Triage Classifier',
          version: '1.0.0',
          title: 'Triage Classifier',
          provider: 'itsm',
          description: 'Auto-classifies incoming tickets',
          category: 'experimental',
          tags: ['ai', 'triage'],
          capabilities: ['classify'],
          requiredPermissions: ['ai:read'],
          isOfficial: false,
          checksum: 'abc',
          isBuiltin: false,
          status: 'active',
          manifest: { inputSchema: {}, outputSchema: {} },
          metrics: { totalCalls: 0, successRate: 0, avgLatencyMs: 0, errorCount: 0 },
        },
      ],
      total: 1,
      page: 1,
      pageSize: 20,
      totalPages: 1,
    });
  });

  it('loads skills on mount', async () => {
    render(
      <App>
        <SkillsAdminPage />
      </App>,
    );

    await waitFor(() => {
      expect(mockedApi.list).toHaveBeenCalled();
    });
  });

  it('keeps the wide table inside a horizontal scroll container instead of overflowing the card', async () => {
    const { container } = render(
      <App>
        <SkillsAdminPage />
      </App>,
    );

    await waitFor(() => {
      expect(container.querySelector('.ant-table-tbody tr.ant-table-row')).toBeTruthy();
    });

    // 8 列 + 固定操作列在窄窗口下必须由表格内部滚动，而不是撑破 Card
    // 后被 Content 的 overflow-x-hidden 裁掉（修复前 table-layout 是 auto，
    // 没有 colgroup 宽度，scrollWidth 会大于父容器）。
    const table = container.querySelector<HTMLTableElement>('.ant-table table');
    expect(table?.style.tableLayout).toBe('fixed');

    const scrollContent = container.querySelector<HTMLElement>('.ant-table-content');
    expect(scrollContent?.style.overflowX).toBe('auto');

    const cols = [...container.querySelectorAll<HTMLTableColElement>('.ant-table colgroup col')];
    expect(cols).toHaveLength(8);
    const totalWidth = cols.reduce((sum, col) => sum + Number.parseInt(col.style.width, 10), 0);
    // 所有列都有显式宽度，且与 Table 的 scroll.x 一致；修复前没有 colgroup
    // 宽度，Table 会按内容把操作列撑到 377px 并溢出 Card。
    expect(totalWidth).toBeGreaterThanOrEqual(1000);
    expect(table?.style.width).toBe(`${totalWidth}px`);
  });

  it('keeps promote/disable in the row overflow menu', async () => {
    mockedApi.promote.mockResolvedValue({ category: 'ga' });
    const { container } = render(
      <App>
        <SkillsAdminPage />
      </App>,
    );

    await waitFor(() => {
      expect(container.querySelector('button[aria-label="操作"]')).toBeTruthy();
    });
    fireEvent.click(container.querySelector('button[aria-label="操作"]') as HTMLButtonElement);

    const promote = await screen.findByText('提升为 GA');
    expect(screen.getByText('禁用')).toBeTruthy();
    fireEvent.click(promote);

    await waitFor(() => {
      expect(mockedApi.promote).toHaveBeenCalledWith('triage_classifier');
    });
  });
});
