import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { App } from 'antd';
import { BPMNWorkflowTemplateApi } from '@/lib/api/bpmn-workflow-template-api';
import WorkflowTemplateCatalog from '../WorkflowTemplateCatalog';

const mockHasPermission = jest.fn();
jest.mock('@/lib/hooks/use-permissions', () => ({
  usePermissions: () => ({ hasPermission: mockHasPermission }),
}));
jest.mock('@/lib/api/bpmn-workflow-template-api', () => ({
  BPMNWorkflowTemplateApi: { list: jest.fn() },
}));
jest.mock('@/components/workflow/BPMNDiagramPreview', () => () => null);

const list = jest.mocked(BPMNWorkflowTemplateApi.list);

beforeEach(() => {
  list.mockReset();
  mockHasPermission.mockReset();
});

function renderCatalog() {
  render(<App><WorkflowTemplateCatalog /></App>);
}

it('流程配置权限不触发模板目录请求', () => {
  mockHasPermission.mockImplementation(code => code === 'bpmn:write');

  renderCatalog();

  expect(list).not.toHaveBeenCalled();
  expect(screen.queryByText('AI 工作流模板目录')).not.toBeInTheDocument();
});

it('模板只读用户可以重试加载，页面不显示创建操作', async () => {
  mockHasPermission.mockImplementation(code => code === 'workflow:read');
  list.mockRejectedValueOnce(new Error('offline'))
    .mockResolvedValueOnce({ items: [], total: 0, page: 1, pageSize: 10, totalPages: 0 });

  renderCatalog();

  expect(await screen.findByText('模板目录加载失败')).toBeInTheDocument();
  expect(screen.queryByRole('table')).not.toBeInTheDocument();
  fireEvent.click(screen.getByRole('button', { name: /重\s*试/ }));

  await waitFor(() => expect(list).toHaveBeenCalledTimes(2));
  expect(await screen.findByRole('table')).toBeInTheDocument();
  expect(screen.queryByRole('button', { name: '创建模板草稿' })).not.toBeInTheDocument();
});
