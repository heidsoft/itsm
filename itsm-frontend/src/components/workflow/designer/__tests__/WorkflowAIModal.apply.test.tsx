import React from 'react';
import { App } from 'antd';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import WorkflowAIModal from '../WorkflowAIModal';
import { BPMNAIApi } from '@/lib/api/bpmn-ai-api';

// AI「应用到画布」回归：画布就绪时必须直接命令 modeler 换图；导入失败不得
// 报成功/关弹窗（假成功）；仅画布未就绪时才退回父组件 prop 路径。

jest.mock('@/lib/api/bpmn-ai-api', () => ({
  BPMNAIApi: { generateBPMN: jest.fn() },
}));

const mockImportXML = jest.fn();
const mockGetBpmnDesignerApi = jest.fn();
jest.mock('../WorkflowCanvas', () => ({
  getBpmnDesignerApi: (...args: unknown[]) => mockGetBpmnDesignerApi(...args),
}));

const REQUIREMENT = '提交请求后由经理审批，审批通过后关闭。';

describe('WorkflowAIModal「应用到画布」', () => {
  const generatedXml = '<bpmn:definitions id="ai-generated" />';

  beforeEach(() => {
    jest.clearAllMocks();
    mockGetBpmnDesignerApi.mockReturnValue({ selectElement: jest.fn(), importXML: mockImportXML });
    (BPMNAIApi.generateBPMN as jest.Mock).mockResolvedValue({ bpmnXml: generatedXml });
    jest.spyOn(console, 'error').mockImplementation(() => {});
  });

  afterEach(() => jest.restoreAllMocks());

  const generateThen = async (onClose = jest.fn()) => {
    render(
      <App>
        <WorkflowAIModal visible onClose={onClose} currentXML="<existing />" workflowName="事件处理流程" />
      </App>
    );
    fireEvent.change(screen.getByLabelText('需求描述'), { target: { value: REQUIREMENT } });
    fireEvent.click(screen.getByRole('button', { name: /生成流程/ }));
    expect(await screen.findByText(generatedXml)).toBeInTheDocument();
    return { onClose };
  };

  it('画布就绪时调用命令式 importXML，而不是只改父组件 prop', async () => {
    mockImportXML.mockResolvedValue(true);
    const onApplyGeneratedProcess = jest.fn();
    render(
      <App>
        <WorkflowAIModal
          visible
          onClose={jest.fn()}
          currentXML="<existing />" workflowName="事件处理流程"
          onApplyGeneratedProcess={onApplyGeneratedProcess}
        />
      </App>
    );
    fireEvent.change(screen.getByLabelText('需求描述'), { target: { value: REQUIREMENT } });
    fireEvent.click(screen.getByRole('button', { name: /生成流程/ }));
    expect(await screen.findByText(generatedXml)).toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', { name: /应用到画布/ }));
    await waitFor(() => expect(mockImportXML).toHaveBeenCalledWith(generatedXml));
    expect(onApplyGeneratedProcess).not.toHaveBeenCalled();
  }, 40_000);

  it('画布未就绪时退回父组件 prop 路径', async () => {
    mockGetBpmnDesignerApi.mockReturnValue(null);
    const onApplyGeneratedProcess = jest.fn();
    render(
      <App>
        <WorkflowAIModal
          visible
          onClose={jest.fn()}
          currentXML="<existing />" workflowName="事件处理流程"
          onApplyGeneratedProcess={onApplyGeneratedProcess}
        />
      </App>
    );
    fireEvent.change(screen.getByLabelText('需求描述'), { target: { value: REQUIREMENT } });
    fireEvent.click(screen.getByRole('button', { name: /生成流程/ }));
    expect(await screen.findByText(generatedXml)).toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', { name: /应用到画布/ }));
    await waitFor(() => expect(onApplyGeneratedProcess).toHaveBeenCalledWith(generatedXml));
    expect(mockImportXML).not.toHaveBeenCalled();
  }, 40_000);

  it('导入失败时不关闭弹窗（不制造假成功）', async () => {
    mockImportXML.mockResolvedValue(false);
    const { onClose } = await generateThen();

    fireEvent.click(screen.getByRole('button', { name: /应用到画布/ }));
    await waitFor(() => expect(mockImportXML).toHaveBeenCalledWith(generatedXml));
    expect(onClose).not.toHaveBeenCalled();
  }, 40_000);
});
