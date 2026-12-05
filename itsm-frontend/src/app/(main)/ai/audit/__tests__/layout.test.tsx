import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { App } from 'antd';

import AIAuditConsole from '../page';
import {
  aiGetAuditLogs,
  aiGetEvaluation,
  type AIEvaluationReport,
} from '@/lib/api/ai-api';

jest.mock('@/lib/api/ai-api', () => ({
  __esModule: true,
  aiGetAuditLogs: jest.fn(),
  aiGetEvaluation: jest.fn(),
  aiUpdateAuditAccepted: jest.fn(),
}));

const mockedGetEvaluation = aiGetEvaluation as jest.MockedFunction<typeof aiGetEvaluation>;
const mockedGetAuditLogs = aiGetAuditLogs as jest.MockedFunction<typeof aiGetAuditLogs>;

const report: AIEvaluationReport = {
  generatedAt: '2026-12-06T02:00:00Z',
  lookbackDays: 30,
  totalFeedback: 128,
  usefulRate: 0.73,
  avgConfidence: 0.81,
  healthScore: 78,
  minHealthDecisions: 10,
  hasData: true,
  acceptedCount: 64,
  rejectedCount: 19,
  pendingCount: 12,
  acceptedRate: 0.77,
  byScenario: [
    {
      kind: 'triage',
      count: 42,
      usefulRate: 0.79,
      acceptedRate: 0.81,
      avgConfidence: 0.84,
      acceptedCount: 21,
      rejectedCount: 5,
      pendingCount: 4,
    },
  ],
  bySkill: [],
  confidenceCalibration: [
    { bucket: '80-100%', midpoint: 0.9, count: 45, usefulRate: 0.82, calibrationError: 0.08 },
  ],
  platform: { llmCallCount: 2431, successRate: 0.986, avgLatencyMs: 842 },
};

const auditLogs = {
  items: [
    {
      id: 1000,
      createdAt: '2026-12-06T01:00:00Z',
      tenantId: 1,
      userId: 1,
      requestId: 'req_1000',
      scenario: 'triage',
      inputRef: 'ticket:9000',
      promptVersion: 'v2026.11',
      model: 'doubao-pro-32k',
      confidence: 0.84,
      accepted: null,
      suggestion: { summary: '检查磁盘' },
      notes: '',
      prompt: 'triage prompt',
      latencyMs: 842,
      totalTokens: 512,
      totalCost: 0.002,
      score: 0.9,
      feedback: '',
    },
  ],
  total: 1,
  page: 1,
  pageSize: 20,
  totalPages: 1,
};

const renderPage = () =>
  render(
    <App>
      <AIAuditConsole />
    </App>,
  );

const cardByTitle = (title: string): HTMLElement => {
  const card = screen.getByText(title).closest<HTMLElement>('.ant-card');
  if (!card) throw new Error(`card not found: ${title}`);
  return card;
};

const tableIn = (root: HTMLElement): HTMLTableElement => {
  const table = root.querySelector<HTMLTableElement>('.ant-table table');
  if (!table) throw new Error('table not found');
  return table;
};

const colWidths = (root: HTMLElement): number[] =>
  [...root.querySelectorAll<HTMLTableColElement>('.ant-table colgroup col')].map(col =>
    Number.parseInt(col.style.width, 10),
  );

describe('AI 评估与审计控制台布局', () => {
  beforeEach(() => {
    jest.clearAllMocks();
    mockedGetEvaluation.mockResolvedValue(report);
    mockedGetAuditLogs.mockResolvedValue(auditLogs);
  });

  it('将「按场景评估」和「置信度校准」放进可等高的响应式栅格，而不是内容驱动的 flex 两列', async () => {
    renderPage();
    await screen.findByText('按场景评估');

    const scenarioCard = cardByTitle('按场景评估');
    const calibrationCard = cardByTitle('置信度校准（高置信 ≠ 高有用）');
    const scenarioCol = scenarioCard.parentElement;
    const calibrationCol = calibrationCard.parentElement;

    // 修复前是 style="display:flex; align-items:flex-start" 的两个 flex:1 卡片：
    // 窄视口下宽度被内容撑成 237 / 304，宽度和高度都不一致。
    expect(scenarioCol).toHaveClass('ant-col', 'ant-col-xs-24', 'ant-col-xl-12');
    expect(calibrationCol).toHaveClass('ant-col', 'ant-col-xs-24', 'ant-col-xl-12');
    expect(scenarioCol?.parentElement).toBe(calibrationCol?.parentElement);
    expect(scenarioCol?.parentElement).toHaveClass('ant-row');

    // 同一行时由栅格拉伸等高，Card 必须吃满 Col 高度。
    expect(scenarioCard.style.height).toBe('100%');
    expect(calibrationCard.style.height).toBe('100%');
  });

  it('三张表都在卡片内部横向滚动，且列宽总和与 scroll.x 一致', async () => {
    renderPage();
    await screen.findByText('按场景评估');

    const scenarioCard = cardByTitle('按场景评估');
    expect(tableIn(scenarioCard).style.tableLayout).toBe('fixed');
    expect(scenarioCard.querySelector<HTMLElement>('.ant-table-content')?.style.overflowX).toBe('auto');
    expect(colWidths(scenarioCard).reduce((sum, width) => sum + width, 0)).toBe(450);

    const calibrationCard = cardByTitle('置信度校准（高置信 ≠ 高有用）');
    expect(tableIn(calibrationCard).style.tableLayout).toBe('fixed');
    expect(colWidths(calibrationCard).reduce((sum, width) => sum + width, 0)).toBe(390);

    const auditCard = screen.getByText(/AI 审计日志/).closest<HTMLElement>('.ant-card');
    if (!auditCard) throw new Error('audit card not found');
    const auditTable = tableIn(auditCard);
    expect(auditTable.style.tableLayout).toBe('fixed');
    expect(auditTable.style.width).toBe('900px');
    expect(auditCard.querySelector<HTMLElement>('.ant-table-content')?.style.overflowX).toBe('auto');

    // 操作列固定在右侧，窄视口横向滚动时「详情」始终可达。
    const actionHeader = auditCard.querySelector('th.ant-table-cell-fix-end');
    expect(actionHeader?.textContent).toContain('操作');
  });

  it('详情抽屉使用 v6 的 size，不再触发 width 弃用告警', async () => {
    const errorSpy = jest.spyOn(console, 'error').mockImplementation(() => {});
    renderPage();
    await screen.findByText('按场景评估');

    fireEvent.click(screen.getAllByText('详情')[0]);

    await waitFor(() => {
      expect(document.querySelector('.ant-drawer-content-wrapper')).toBeTruthy();
    });
    const messages = errorSpy.mock.calls.flat().join(' ');
    expect(messages).not.toContain('`width` is deprecated');
    errorSpy.mockRestore();
  });
});
