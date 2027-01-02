import React from 'react';
import { render, act } from '@testing-library/react';
import BPMNDesigner, { type BpmnDesignerApi } from '@/components/workflow/BPMNDesigner';
import * as BpmnModeler from 'bpmn-js/lib/Modeler';

// AI「应用到画布」回归：命令式 importXML 必须直接对已初始化的 modeler 换图，
// 不能只依赖 currentXML prop 的回环判定（判定命中时会导致「应用成功但画布不变」）。

const mockOn = jest.fn();
const mockZoom = jest.fn(() => 1);
const NORMALIZED_XML = '<definitions id="normalized" />';

jest.mock('bpmn-js/lib/Modeler', () => {
  return jest.fn().mockImplementation(() => ({
    createDiagram: jest.fn().mockResolvedValue({}),
    importXML: jest.fn().mockResolvedValue({}),
    saveXML: jest.fn().mockResolvedValue({ xml: '<definitions id="normalized" />' }),
    saveSVG: jest.fn().mockResolvedValue({ svg: '<svg/>' }),
    on: mockOn,
    destroy: jest.fn(),
    get: jest.fn().mockImplementation((name: string) => {
      if (name === 'canvas') return { zoom: mockZoom, addMarker: jest.fn(), removeMarker: jest.fn(), viewbox: jest.fn(() => ({})) };
      if (name === 'selection') return { get: jest.fn().mockReturnValue([]), select: jest.fn() };
      if (name === 'elementRegistry') return { filter: jest.fn().mockReturnValue([]), get: jest.fn() };
      if (name === 'modeling') return { removeElements: jest.fn() };
      if (name === 'moddle') return { create: jest.fn() };
      return {};
    }),
  }));
});
jest.mock('diagram-js/lib/features/grid-snapping', () => ({}));
jest.mock('antd', () => {
  const actual = jest.requireActual('antd');
  return {
    ...actual,
    message: { success: jest.fn(), error: jest.fn(), warning: jest.fn(), info: jest.fn() },
    App: Object.assign(
      (props: { children?: React.ReactNode }) => require('react').createElement(actual.App, props),
      { useApp: () => ({ message: { success: jest.fn(), error: jest.fn(), warning: jest.fn() }, modal: { confirm: jest.fn() }, notification: {} }) }
    ),
  };
});

const sizeRect = () => ({
  width: 800, height: 600, x: 0, y: 0, top: 0, right: 800, bottom: 600, left: 0, toJSON: () => ({}),
});

describe('BPMNDesigner 画布 API', () => {
  beforeEach(() => {
    jest.clearAllMocks();
    jest.useFakeTimers();
    Element.prototype.getBoundingClientRect = jest.fn(sizeRect);
  });
  afterEach(() => jest.useRealTimers());

  const mountReadyDesigner = () => {
    const apiRef: { current: BpmnDesignerApi | null } = { current: null };
    const onChange = jest.fn();
    const view = render(<BPMNDesigner xml="" onSave={jest.fn()} onChange={onChange} apiRef={apiRef} />);
    act(() => { jest.advanceTimersByTime(300); });
    return { apiRef, onChange, rerender: view.rerender };
  };

  it('校验画布时保留顺序流端点，同时拦截实际断开的连线', async () => {
    const { apiRef } = mountReadyDesigner();
    const modeler = (BpmnModeler.default as unknown as jest.Mock).mock.results[0].value;
    const getService = modeler.get.getMockImplementation();
    const flow = {
      id: 'Flow_1',
      type: 'bpmn:SequenceFlow',
      source: { id: 'Start' },
      target: { id: 'End' } as { id: string } | null,
    };
    const elements = [
      { id: 'Start', type: 'bpmn:StartEvent', outgoing: [flow] },
      { id: 'End', type: 'bpmn:EndEvent', incoming: [flow] },
      flow,
    ];
    modeler.get.mockImplementation((name: string) =>
      name === 'elementRegistry' ? { filter: elements.filter.bind(elements) } : getService(name)
    );
    await expect(apiRef.current!.validate()).resolves.toEqual([]);
    flow.target = null;
    await expect(apiRef.current!.validate()).resolves.toContainEqual(
      expect.objectContaining({ type: 'error', elementId: 'Flow_1' })
    );
  });

  it('暴露 importXML，并对已初始化的 modeler 直接换图', async () => {
    const { apiRef, onChange } = mountReadyDesigner();
    expect(apiRef.current).not.toBeNull();
    expect(typeof apiRef.current!.importXML).toBe('function');

    const aiXML = '<definitions id="ai-generated" />';
    await act(async () => { await apiRef.current!.importXML(aiXML); });

    const modeler = (BpmnModeler.default as unknown as jest.Mock).mock.results[0].value;
    expect(modeler.importXML).toHaveBeenCalledWith(aiXML);
    // DI 补全后的 XML 必须回传父组件，保证保存用的是画布真实内容
    expect(onChange).toHaveBeenCalledWith(NORMALIZED_XML);
    expect(mockZoom).toHaveBeenCalledWith('fit-viewport');
  });

  it('父组件回传相同 XML 时不会再触发第二次导入', async () => {
    const { apiRef, rerender, onChange } = mountReadyDesigner();
    const aiXML = '<definitions id="ai-generated" />';
    await act(async () => { await apiRef.current!.importXML(aiXML); });

    const modeler = (BpmnModeler.default as unknown as jest.Mock).mock.results[0].value;
    const callsAfterApply = modeler.importXML.mock.calls.length;
    expect(callsAfterApply).toBeGreaterThanOrEqual(1);

    // 回环：父组件收到 onChange 后把规范化 XML 作为 prop 传回
    const normalized = onChange.mock.calls[onChange.mock.calls.length - 1][0];
    rerender(<BPMNDesigner xml={normalized} onSave={jest.fn()} onChange={onChange} apiRef={apiRef} />);
    await act(async () => { jest.advanceTimersByTime(300); });

    // 命令式已经换过图，回环不应再新增 importXML 调用
    expect(modeler.importXML).toHaveBeenCalledTimes(callsAfterApply);
  });
});
