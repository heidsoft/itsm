'use client';

import React, { useEffect, useRef, useState, useCallback } from 'react';
import type { InputRef, MenuProps } from 'antd';
import { Button, Tooltip, App, Input, Dropdown, Alert } from 'antd';
import {
  Save,
  PlayCircle,
  ZoomIn,
  ZoomOut,
  Maximize,
  Undo,
  Redo,
  Trash2,
  FileJson,
  Download,
  Upload,
  Search,
  AlignLeft,
  AlignCenter,
  AlignRight,
  PanelTop,
  Rows2,
  PanelBottom,
  AlignHorizontalDistributeCenter,
  AlignVerticalDistributeCenter,
  Grid,
  Copy,
  ClipboardPaste,
  ChevronDown,
  ChevronUp,
  ListChecks,
  Settings,
  Bug,
  X
} from 'lucide-react';
import BpmnModeler from 'bpmn-js/lib/Modeler';
import itsmModdleDescriptor from './itsm-moddle-descriptor';
import gridModule from 'diagram-js/lib/features/grid-snapping';
import { zhTranslateModule } from './bpmnZhTranslate';
import { defaultNodeName } from './bpmnDefaultNames';
import { ensureBpmnDI, hasBpmnDiagramWithShapes } from './bpmnAutoLayout';
import { formatElementType, toShortType, typeSearchTerms } from './bpmnElementTypes';
import { normalizeNodeProperties, readReferenceId, type ModdleCreate } from './bpmnPropertyWrite';
import { buildConnectivityIssues, type ConnectivityElement } from './designer/localValidation';
import { useI18n } from '@/lib/i18n/useI18n';


import 'bpmn-js/dist/assets/diagram-js.css';
import 'bpmn-js/dist/assets/bpmn-font/css/bpmn.css';

interface BPMNDesignerProps {
  xml: string;
  onSave: (xml: string) => void;
  onChange?: (xml: string) => void;
  onDeploy?: (xml: string) => void;
  readOnly?: boolean;
  height?: number | string;
  onSelectionChange?: (selection: BpmnNodeSelection | null) => void;
  /**
   * 画布 XML 序列化失败/恢复时通知父组件。失败期间禁止保存，
   * 否则父组件会拿着上一次的旧 XML 上报“保存成功”。
   */
  onSerializeError?: (error: string | null) => void;
  /**
   * 命令式 API 容器。父组件传入 ref-like 对象，
   * 组件内部会把 { updateElementProperties, fitViewport } 写入 ref.current
   */
  apiRef?: { current: BpmnDesignerApi | null };
}

/**
 * 暴露给父组件的命令式 API
 */
export interface BpmnDesignerApi {
  updateElementProperties: (elementId: string, properties: Record<string, unknown>) => boolean;
  fitViewport: () => void;
  getXML: () => Promise<string | null>;
  validate: () => Promise<any[]>;
  selectElement: (elementId: string) => boolean;
  /**
   * 用外部 XML 命令式替换画布内容（AI 生成 / 模板套用等）。
   * 与 xml prop 同步互补：直接对已初始化的 modeler 换图，返回是否成功导入。
   * 内部同步占位回环 ref，父组件随后回传的 XML 不会被重复导入。
   */
  importXML: (xml: string) => Promise<boolean>;
  /** 用画布当前真实值重新通知选中节点（撤销/重做/外部变更后调用） */
  resyncSelection: () => void;
}

/**
 * BPMN 节点当前选中信息。
 * null 表示当前未选中任何元素。
 */
export interface BpmnNodeSelection {
  id: string;
  type: string; // bpmn:UserTask / bpmn:ServiceTask / bpmn:ExclusiveGateway 等
  name?: string;
  businessObject?: Record<string, unknown>;
}

// 搜索结果项
interface SearchMatch {
  id: string;
  name: string;
  /** 已本地化的元素类型名，缺失时回退 bpmn 短类型 */
  typeLabel: string;
}

interface LiveElement {
  id: string;
  type?: string;
  businessObject?: Record<string, unknown>;
}

/** 画布几何元素：搜索定位需要绝对坐标和尺寸 */
interface CanvasElement extends LiveElement {
  hidden?: boolean;
  parent?: LiveElement | null;
  x?: number;
  y?: number;
  width?: number;
  height?: number;
  absoluteMidpoint?: { x: number; y: number };
}

/** 画布上可被搜索命中的元素：根平面、标签、隐藏元素与无业务对象的图形不参与匹配 */
const isSearchableElement = (element: CanvasElement): boolean =>
  Boolean(element.businessObject) && Boolean(element.parent) && !element.hidden && element.type !== 'label';

const SEARCH_HIT_MARKER = 'bpmn-search-hit';
const SEARCH_ACTIVE_MARKER = 'bpmn-search-hit-active';

/** 判断事件目标是否为可编辑元素（输入框/文本域），快捷键不应劫持 */
const isEditableTarget = (target: EventTarget | null): boolean => {
  const el = target as HTMLElement | null;
  if (!el) return false;
  return el.tagName === 'INPUT' || el.tagName === 'TEXTAREA' || el.isContentEditable;
};

/**
 * 把画布元素当前值快照成面板契约。
 * 这里刻意做浅拷贝：面板必须显示“模型里现在的值”，而不是“刚刚请求写入的值”。
 * 传引用会让 React 认为对象未变化而不重渲染；直接合并请求补丁则会把
 * 静默写入失败伪装成成功。
 */
const buildNodeSelection = (el: LiveElement): BpmnNodeSelection => {
  const businessObject = el.businessObject || {};
  return {
    id: el.id,
    type: el.type || (businessObject.$type as string) || 'unknown',
    name: typeof businessObject.name === 'string' ? businessObject.name : undefined,
    businessObject: { ...businessObject, $type: businessObject.$type },
  };
};

const BPMNDesigner: React.FC<BPMNDesignerProps> = ({
  xml = '',
  onSave,
  onChange,
  onDeploy,
  readOnly = false,
  height = 600,
  onSelectionChange,
  onSerializeError,
  apiRef,
}) => {
  const { message } = App.useApp();
  const { t } = useI18n();
  const containerRef = useRef<HTMLDivElement>(null);
  const modelerRef = useRef<BpmnModeler | null>(null);
  const initAttemptedRef = useRef(false);
  const [currentXML, setCurrentXML] = useState(xml);
  const [zoom, setZoom] = useState(1);
  const [canUndo, setCanUndo] = useState(false);
  const [canRedo, setCanRedo] = useState(false);
  const [showGrid, setShowGrid] = useState(true);
  const [snapToGrid, setSnapToGrid] = useState(true);
  const [searchOpen, setSearchOpen] = useState(false);
  const [searchKeyword, setSearchKeyword] = useState('');
  const [searchMatches, setSearchMatches] = useState<SearchMatch[]>([]);
  /** 当前定位到的命中下标，-1 表示尚未定位任何命中 */
  const [searchActiveIndex, setSearchActiveIndex] = useState(-1);
  const [selectedElements, setSelectedElements] = useState<string[]>([]);

  // ---------------------------------------------------------------------------
  // refs：保持回调/配置的最新引用，保证 modeler 只初始化一次（不随编辑重建）
  // ---------------------------------------------------------------------------
  const onChangeRef = useRef(onChange);
  const onSaveRef = useRef(onSave);
  const onSelectionChangeRef = useRef(onSelectionChange);
  const onSerializeErrorRef = useRef(onSerializeError);
  const messageRef = useRef(message);
  const tRef = useRef(t);
  const snapToGridRef = useRef(snapToGrid);
  const showGridRef = useRef(showGrid);
  const selectedElementsRef = useRef<string[]>([]);
  const currentXMLRef = useRef(currentXML);
  const latestPropXMLRef = useRef(xml);
  const [serializeError, setSerializeError] = useState<string | null>(null);
  const serializeErrorRef = useRef<string | null>(null);

  useEffect(() => {
    onChangeRef.current = onChange;
    onSaveRef.current = onSave;
    onSelectionChangeRef.current = onSelectionChange;
    onSerializeErrorRef.current = onSerializeError;
    messageRef.current = message;
    tRef.current = t;
  }, [onChange, onSave, onSelectionChange, onSerializeError, message, t]);

  useEffect(() => {
    snapToGridRef.current = snapToGrid;
    showGridRef.current = showGrid;
    selectedElementsRef.current = selectedElements;
    currentXMLRef.current = currentXML;
  }, [snapToGrid, showGrid, selectedElements, currentXML]);

  // 防抖同步 XML：命令触发后延迟序列化，避免连续操作时反复 saveXML
  const xmlSyncTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  // 最近一次通过 onChange 向外发出的 XML，用于识别父组件回传的"回环"更新
  const emittedXmlRef = useRef<string | null>(xml || null);
  // import 并发令牌：仅接受最新一次导入的结果
  const importTokenRef = useRef(0);

  // 节点搜索：命中集合需要在命令变化时按当前关键字重算，因此用 ref 传递重算入口
  const searchKeywordRef = useRef('');
  const rerunSearchRef = useRef<() => void>(() => {});
  const searchInputRef = useRef<InputRef | null>(null);
  const markedSearchIdsRef = useRef<string[]>([]);

  /** 撤销/重做可用状态（来自 bpmn-js 原生命令栈） */
  const syncCommandStackState = useCallback(() => {
    const modeler = modelerRef.current;
    if (!modeler) return;
    try {
      const commandStack = modeler.get('commandStack') as {
        canUndo: () => boolean;
        canRedo: () => boolean;
      };
      setCanUndo(commandStack.canUndo());
      setCanRedo(commandStack.canRedo());
    } catch {
      // commandStack 不可用时保持现状
    }
  }, []);

  /**
   * 序列化失败必须可见并阻断保存：一旦 saveXML 抛错，画布就没有可信的 XML，
   * 继续用上一次缓存的 XML 走保存会静默丢掉之后的所有编辑。
   */
  const reportSerializeError = useCallback((error: string | null) => {
    if (serializeErrorRef.current === error) return;
    serializeErrorRef.current = error;
    setSerializeError(error);
    onSerializeErrorRef.current?.(error);
    if (error) {
      messageRef.current.error(`流程无法序列化，画布已停止同步：${error}`);
    }
  }, []);

  const scheduleXmlSync = useCallback((delay = 150) => {
    if (xmlSyncTimerRef.current) clearTimeout(xmlSyncTimerRef.current);
    xmlSyncTimerRef.current = setTimeout(async () => {
      const modeler = modelerRef.current;
      if (!modeler) return;
      try {
        const result = await modeler.saveXML({ format: true });
        if (result.xml) {
          setCurrentXML(result.xml);
          emittedXmlRef.current = result.xml;
          reportSerializeError(null);
          onChangeRef.current?.(result.xml);
        }
      } catch (err) {
        console.error('Failed to serialize BPMN XML:', err);
        reportSerializeError(err instanceof Error ? err.message : String(err));
      }
    }, delay);
  }, [reportSerializeError]);

  // 等待容器具有有效尺寸后再初始化 BPMN Modeler
  // bpmn-js 在容器尺寸为 0 时会抛出 "Cannot read properties of undefined (reading 'root-0')"
  const initializeModeler = useCallback(() => {
    if (!containerRef.current || modelerRef.current || initAttemptedRef.current) {
      return;
    }

    const rect = containerRef.current.getBoundingClientRect();
    if (rect.width <= 0 || rect.height <= 0) {
      // 容器尚未布局完成，由外部重试逻辑处理
      return;
    }

    try {
      const additionalModules = [gridModule, zhTranslateModule];

      const modeler = new BpmnModeler({
        container: containerRef.current,
        additionalModules,
        moddleExtensions: { itsm: itsmModdleDescriptor },
        grid: {
          size: 10,
          visible: showGridRef.current,
        },
      });

      modelerRef.current = modeler;
      initAttemptedRef.current = true;

      // 新拖入的节点默认无 name，待办列表会退化成英文 key 直出。
      // 仅在用户创建节点（shape.create 命令）后补一个中文默认名；导入的存量节点不动。
      modeler.on(
        'commandStack.shape.create.postExecuted',
        (event: { context?: { shape?: { businessObject?: { $type?: string; name?: string } } } }) => {
          const shape = event?.context?.shape;
          const businessObject = shape?.businessObject;
          if (!businessObject || (businessObject.name && businessObject.name.trim())) {
            return;
          }
          const name = defaultNodeName(businessObject.$type ?? '');
          if (!name) {
            return;
          }
          try {
            const modeling = modeler.get('modeling') as {
              updateProperties: (element: unknown, properties: Record<string, unknown>) => void;
            };
            modeling.updateProperties(shape, { name });
          } catch (err) {
            console.warn('[BPMNDesigner] failed to set default node name', err);
          }
        }
      );

      // 在 bpmn-js 完成 XML 解析、准备调用 importDefinitions 渲染之前，
      // 对缺 <bpmndi:BPMNDiagram> 的 Definitions 注入自动布局的 DI。
      // 这是一个高优先级 (1500) 监听器，比 BaseModeler 默认的 _collectIds (1000) 更早运行；
      // 我们只 mutate event.definitions，不返回值，从而不影响后续默认流程。
      // 场景：AI 生成 / 模板导入的 BPMN XML 常常只有流程节点而没有 DI 部分，
      // 不补全的话 importDefinitions 会在渲染阶段抛 'no diagram to display'。
      modeler.on(
        'import.parse.complete',
        1500,
        (event: { definitions?: unknown; error?: unknown }) => {
          if (event?.error || !event.definitions) return;
          const definitions = event.definitions as Parameters<typeof hasBpmnDiagramWithShapes>[0];
          // 用严格判据：只带空壳 plane（零 shape/edge）的定义同样必须重建，
          // 否则 Modeler 认为 DI 已存在，画布空白且不报错。
          if (hasBpmnDiagramWithShapes(definitions)) return;
          try {
            const moddle = modeler.get('moddle');
            ensureBpmnDI(
              moddle as unknown as Parameters<typeof ensureBpmnDI>[0],
              definitions as Parameters<typeof ensureBpmnDI>[1]
            );
          } catch (err) {
            console.warn('[BPMNDesigner] failed to inject BPMNDI for missing diagrams', err);
          }
        }
      );

      // 加载初始 XML（仅挂载时使用当时的 prop，后续变化由 [xml] effect 处理）
      const importInitial = async () => {
        try {
          const initialXML = latestPropXMLRef.current;
          if (initialXML) {
            await modeler.importXML(initialXML);
            setCurrentXML(initialXML);
          } else {
            await modeler.createDiagram();
          }
        } catch (err) {
          console.error('Failed to import initial XML:', err);
          messageRef.current.error(tRef.current('bpmnDesigner.messages.loadFailed'));
          return;
        }
        // 避免 React StrictMode 卸载后渲染丢失
        if (modelerRef.current !== modeler) return;
        try {
          const canvas = modeler.get('canvas') as { zoom: (level?: string | number) => number };
          canvas.zoom('fit-viewport');
        } catch (renderErr) {
          console.error('Error after XML import:', renderErr);
        }
        rerunSearchRef.current();
      };
      void importInitial();

      // 命令栈变化：同步撤销/重做状态 + 防抖序列化 XML 推给父组件
      modeler.on('commandStack.changed', () => {
        syncCommandStackState();
        scheduleXmlSync();
        // 元素增删/改名后命中集合会失真，按当前关键字重算，避免点到已删除的节点
        rerunSearchRef.current();
      });

      // 视口变化（滚轮缩放、fit-viewport 等）时同步缩放比例显示
      modeler.on('canvas.viewbox.changed', (event: { viewbox?: { scale?: number } }) => {
        const scale = event?.viewbox?.scale;
        if (typeof scale === 'number' && scale > 0) {
          setZoom(scale);
        }
      });

      // 选中变化：更新本地选中集合，并通知父组件（驱动节点属性面板）
      modeler.on('selection.changed', () => {
        const selection = modeler.get('selection') as { get: () => LiveElement[] };
        const elements = selection.get() || [];
        setSelectedElements(elements.map(e => e.id));

        const cb = onSelectionChangeRef.current;
        if (!cb) return;
        const el = elements[0];
        if (!el) {
          cb(null);
          return;
        }
        cb(buildNodeSelection(el));
      });

      // 初始网格吸附状态
      try {
        const gridSnapping = modeler.get('gridSnapping') as
          | { setActive?: (active: boolean) => void }
          | undefined;
        gridSnapping?.setActive?.(snapToGridRef.current);
      } catch {
        // gridSnapping 服务不可用时忽略
      }
    } catch (err) {
      console.error('Failed to initialize BPMN Modeler:', err);
      initAttemptedRef.current = false;
    }
  }, [syncCommandStackState, scheduleXmlSync]);

  // 初始化 BPMN Modeler - 等待容器布局完成（initializeModeler 引用稳定，effect 仅在挂载时执行）
  useEffect(() => {
    if (!containerRef.current) return;

    let retryTimer: ReturnType<typeof setTimeout> | null = null;
    let retryCount = 0;
    const MAX_RETRIES = 30;
    const RETRY_DELAY = 100;

    const tryInit = () => {
      if (modelerRef.current) return;
      if (!containerRef.current) return;
      const rect = containerRef.current.getBoundingClientRect();
      // 仅当容器显示状态为可见时才初始化（避免被其他面板遮挡时启动）
      const isVisible = rect.width > 100 && rect.height > 100;
      if (isVisible) {
        initializeModeler();
      } else if (retryCount < MAX_RETRIES) {
        retryCount++;
        retryTimer = setTimeout(tryInit, RETRY_DELAY);
      } else {
        // 最后一次重试时强制尝试初始化
        initializeModeler();
      }
    };

    // 使用 setTimeout 确保 DOM 已完成布局
    retryTimer = setTimeout(tryInit, 200);

    return () => {
      if (retryTimer !== null) {
        clearTimeout(retryTimer);
      }
      if (modelerRef.current) {
        try {
          modelerRef.current.destroy();
        } catch (err) {
          console.warn('BPMN Modeler destroy failed:', err);
        }
        modelerRef.current = null;
      }
      initAttemptedRef.current = false;
    };
  }, [initializeModeler]);

  // 同步 xml prop 变化（版本切换、模板选择、AI 生成等外部来源）
  // 通过 emittedXmlRef 识别"编辑回环"：父组件把 onChange 发出的 XML 原样传回时不重新导入，
  // 否则每次编辑都会触发 importXML 导致视口重置、选中丢失、命令栈被清空。
  const lastPropXmlRef = useRef(xml);
  useEffect(() => {
    latestPropXMLRef.current = xml;
    if (xml === lastPropXmlRef.current) return;
    lastPropXmlRef.current = xml;
    if (xml && xml === emittedXmlRef.current) return;

    const modeler = modelerRef.current;
    if (!modeler || !xml) return;

    const token = ++importTokenRef.current;
    modeler
      .importXML(xml)
      .then(async () => {
        if (token !== importTokenRef.current || modelerRef.current !== modeler) return;
        // AI / 模板来源的 XML 经常缺少 <bpmndi:BPMNDiagram>（DI 坐标部分），
        // bpmn-js 解析 moddle 成功但画布渲染时报 "no diagram to display"。
        // 这里立即 saveXML 让 moddle writer 自动补全 BPMNDI（默认坐标 + 形状），
        // 再通过 onChange 回填父组件，保证后续保存 / 编辑都有完整 DI。
        let normalizedXml: string | null = xml;
        try {
          const saved = await modeler.saveXML({ format: true });
          if (saved && typeof saved.xml === 'string' && saved.xml.length > 0) {
            normalizedXml = saved.xml;
            emittedXmlRef.current = saved.xml;
            // 告诉父组件使用补全后的 XML，避免下次又被识别为“外部新 XML”而重复导入。
            onChangeRef.current?.(saved.xml);
          }
        } catch (saveErr) {
          console.error('Failed to normalize XML after import:', saveErr);
        }
        try {
          const canvas = modeler.get('canvas') as { zoom: (level?: string) => number };
          canvas.zoom('fit-viewport');
        } catch (err) {
          console.error('Failed to fit viewport after import:', err);
        }
        setCurrentXML(normalizedXml ?? xml);
        // 导入新流程会重置命令栈
        setCanUndo(false);
        setCanRedo(false);
        // 旧命中 id 属于上一张图，必须按新 registry 重算
        rerunSearchRef.current();
      })
      .catch((err: Error & { warnings?: unknown }) => {
        if (token !== importTokenRef.current) return;
        console.error('Failed to import XML:', err);
        // 最后的全跳保险：极少数情况下 import.parse.complete 阶段注入 DI 仍不生效
        // （例如原始 XML 本身解析失败或 DI 补全失败），跳过错误让用户至少看到提示。
        const detail = err?.message || t('bpmnDesigner.messages.importFailed');
        message.error(`${t('bpmnDesigner.messages.importFailed')}: ${detail}`);
      });
  }, [xml, t]);

  // 卸载时清理防抖定时器
  useEffect(() => {
    return () => {
      if (xmlSyncTimerRef.current) clearTimeout(xmlSyncTimerRef.current);
    };
  }, []);

  // 保存：只有序列化成功才交给父组件，失败时绝不回退到缓存 XML
  const handleSave = useCallback(async () => {
    if (readOnly) return;
    const modeler = modelerRef.current;
    if (!modeler) return;
    try {
      const result = await modeler.saveXML({ format: true });
      if (!result.xml) throw new Error('序列化结果为空');
      setCurrentXML(result.xml);
      emittedXmlRef.current = result.xml;
      reportSerializeError(null);
      onSaveRef.current?.(result.xml);
    } catch (err) {
      console.error('Failed to save XML:', err);
      reportSerializeError(err instanceof Error ? err.message : String(err));
    }
  }, [readOnly, reportSerializeError]);

  // 部署
  const handleDeploy = useCallback(() => {
    if (onDeploy && !readOnly) {
      onDeploy(currentXMLRef.current);
    }
  }, [onDeploy, readOnly]);

  // 导出图片
  const handleExportSVG = useCallback(async () => {
    if (!modelerRef.current) return;
    try {
      const result = await modelerRef.current.saveSVG();
      if (result.svg) {
        const blob = new Blob([result.svg], { type: 'image/svg+xml' });
        const url = URL.createObjectURL(blob);
        const link = document.createElement('a');
        link.href = url;
        link.download = 'workflow.svg';
        link.click();
        URL.revokeObjectURL(url);
        message.success(t('bpmnDesigner.messages.exportSvg'));
      }
    } catch {
      message.error(t('bpmnDesigner.messages.exportFailed'));
    }
  }, [message, t]);

  // 导出XML
  const handleExportXML = useCallback(() => {
    const blob = new Blob([currentXMLRef.current], { type: 'application/xml' });
    const url = URL.createObjectURL(blob);
    const link = document.createElement('a');
    link.href = url;
    link.download = 'workflow.bpmn';
    link.click();
    URL.revokeObjectURL(url);
    message.success(t('bpmnDesigner.messages.exportBpmn'));
  }, [message, t]);

  // 导入XML
  const handleImportXML = useCallback(
    (event: React.ChangeEvent<HTMLInputElement>) => {
      const file = event.target.files?.[0];
      if (!file) return;

      const reader = new FileReader();
      reader.onload = e => {
        const content = e.target?.result as string;
        modelerRef.current
          ?.importXML(content)
          .then(() => {
            message.success(t('bpmnDesigner.messages.importSuccess'));
            setCurrentXML(content);
            setCanUndo(false);
            setCanRedo(false);
            // 导入视为外部流程变更，同步给父组件
            emittedXmlRef.current = content;
            lastPropXmlRef.current = content;
            onChangeRef.current?.(content);
          })
          .catch((err: Error) => {
            message.error(t('bpmnDesigner.messages.importFailed') + ': ' + err.message);
          });
      };
      reader.readAsText(file);
      // 允许重复选择同一文件
      event.target.value = '';
    },
    [message, t]
  );

  // 缩放
  const handleZoom = useCallback((delta: number | 'original') => {
    if (!modelerRef.current) return;
    try {
      const canvas = modelerRef.current.get('canvas') as {
        zoom: (level: number) => void;
        viewbox: () => { scale: number };
      };
      const scale = delta === 'original' ? 1 : Math.min(Math.max(canvas.viewbox().scale + delta, 0.2), 4);
      canvas.zoom(scale);
    } catch (err) {
      messageRef.current.error(tRef.current('bpmnDesigner.buttons.zoomFailed'));
    }
  }, []);

  // 适应画布
  const handleZoomReset = useCallback(() => {
    if (!modelerRef.current) return;
    try {
      const canvas = modelerRef.current.get('canvas') as { zoom: (level: string) => void };
      canvas.zoom('fit-viewport');
    } catch (err) {
      messageRef.current.error(tRef.current('bpmnDesigner.buttons.zoomFailed'));
    }
  }, []);

  // 撤销/重做：直接使用 bpmn-js 原生命令栈，保证视口/选中和性能稳定
  const handleUndo = useCallback(() => {
    if (readOnly) return;
    const modeler = modelerRef.current;
    if (!modeler) return;
    try {
      const commandStack = modeler.get('commandStack') as { undo: () => void; canUndo: () => boolean };
      if (!commandStack.canUndo()) return;
      commandStack.undo();
    } catch (err) {
      console.error('Undo failed:', err);
    }
  }, [readOnly]);

  const handleRedo = useCallback(() => {
    if (readOnly) return;
    const modeler = modelerRef.current;
    if (!modeler) return;
    try {
      const commandStack = modeler.get('commandStack') as { redo: () => void; canRedo: () => boolean };
      if (!commandStack.canRedo()) return;
      commandStack.redo();
    } catch (err) {
      console.error('Redo failed:', err);
    }
  }, [readOnly]);

  // 删除选中
  const handleDelete = useCallback(() => {
    if (!modelerRef.current || readOnly) return;
    const selectionObj = modelerRef.current.get('selection') as { get: () => any[] } | undefined;
    const modelingObj = modelerRef.current.get('modeling') as
      | { removeElements: (elements: any[]) => void }
      | undefined;
    const selection = selectionObj?.get?.() || [];
    if (selection.length > 0 && modelingObj) {
      modelingObj.removeElements(selection);
      message.success(t('bpmnDesigner.messages.elementsDeleted', { count: selection.length }));
    }
  }, [readOnly, message, t]);

  // 全选
  const handleSelectAll = useCallback(() => {
    if (!modelerRef.current) return;
    const elementRegistry = modelerRef.current.get('elementRegistry') as {
      filter: (fn: (element: any) => boolean) => any[];
    };
    const selection = modelerRef.current.get('selection') as {
      select: (elements: any[]) => void;
    };

    // 选择所有可见元素
    const allElements = elementRegistry.filter(element => !element.hidden && element.type !== 'label');
    selection.select(allElements);
    message.success(t('bpmnDesigner.messages.elementsSelected', { count: allElements.length }));
  }, [message, t]);

  // 复制
  const handleCopy = useCallback(() => {
    if (!modelerRef.current || readOnly) return;
    const ids = selectedElementsRef.current;
    if (ids.length === 0) return;
    try {
      const copyPaste = modelerRef.current.get('copyPaste') as {
        copy: (elements: any[]) => void;
      };
      const elementRegistry = modelerRef.current.get('elementRegistry') as {
        get: (id: string) => any;
      };

      const elements = ids.map(id => elementRegistry.get(id)).filter(Boolean);
      if (elements.length > 0) {
        copyPaste.copy(elements);
        message.success(t('bpmnDesigner.messages.elementsCopied', { count: elements.length }));
      }
    } catch (err) {
      console.error('Copy failed:', err);
    }
  }, [readOnly, message, t]);

  // 粘贴
  const handlePaste = useCallback(() => {
    if (!modelerRef.current || readOnly) return;
    try {
      const copyPaste = modelerRef.current.get('copyPaste') as {
        paste: (options?: { point?: { x: number; y: number } }) => any[];
        isClipboardEmpty: () => boolean;
      };

      if (copyPaste.isClipboardEmpty()) {
        message.warning(t('bpmnDesigner.messages.clipboardEmpty'));
        return;
      }

      const pastedElements = copyPaste.paste();
      if (pastedElements.length > 0) {
        message.success(t('bpmnDesigner.messages.elementsPasted', { count: pastedElements.length }));
      }
    } catch (err) {
      console.error('Paste failed:', err);
    }
  }, [readOnly, message, t]);

  // 对齐操作
  const handleAlign = useCallback(
    (type: 'left' | 'center' | 'right' | 'top' | 'middle' | 'bottom') => {
      if (!modelerRef.current || readOnly) return;
      if (selectedElementsRef.current.length < 2) return;
      const alignElements = modelerRef.current.get('alignElements') as {
        trigger: (type: string) => void;
      };

      try {
        alignElements.trigger(type);
        const alignMsg =
          type === 'left' ? t('bpmnDesigner.messages.alignLeftSuccess') :
          type === 'center' ? t('bpmnDesigner.messages.alignCenterSuccess') :
          type === 'right' ? t('bpmnDesigner.messages.alignRightSuccess') :
          type === 'top' ? t('bpmnDesigner.messages.alignTopSuccess') :
          type === 'middle' ? t('bpmnDesigner.messages.alignMiddleSuccess') :
          t('bpmnDesigner.messages.alignBottomSuccess');
        message.success(alignMsg);
      } catch (err) {
        console.error('Align failed:', err);
        message.error(t('bpmnDesigner.messages.alignFailed'));
      }
    },
    [readOnly, message, t]
  );

  // 分布操作
  const handleDistribute = useCallback(
    (direction: 'horizontal' | 'vertical') => {
      if (!modelerRef.current || readOnly) return;
      if (selectedElementsRef.current.length < 3) return;
      const distributeElements = modelerRef.current.get('distributeElements') as {
        trigger: (type: string) => void;
      };

      try {
        distributeElements.trigger(direction);
        message.success(
          direction === 'horizontal'
            ? t('bpmnDesigner.messages.distributeHorizontalSuccess')
            : t('bpmnDesigner.messages.distributeVerticalSuccess')
        );
      } catch (err) {
        console.error('Distribute failed:', err);
        message.error(t('bpmnDesigner.messages.distributeFailed'));
      }
    },
    [readOnly, message, t]
  );

  // 切换网格显示
  const toggleGrid = useCallback(() => {
    const newShowGrid = !showGridRef.current;
    setShowGrid(newShowGrid);
    showGridRef.current = newShowGrid;

    try {
      const grid = modelerRef.current?.get('grid') as { toggle?: () => void } | undefined;
      grid?.toggle?.();
    } catch (err) {
      console.warn('Grid toggle not supported:', err);
    }
  }, []);

  // 切换网格吸附
  const toggleSnapToGrid = useCallback(() => {
    const newSnapToGrid = !snapToGridRef.current;
    setSnapToGrid(newSnapToGrid);
    snapToGridRef.current = newSnapToGrid;

    try {
      const gridSnapping = modelerRef.current?.get('gridSnapping') as
        | { setActive?: (active: boolean) => void }
        | undefined;
      gridSnapping?.setActive?.(newSnapToGrid);
    } catch (err) {
      console.warn('Grid snapping toggle not supported:', err);
    }

    message.success(
      newSnapToGrid ? t('bpmnDesigner.messages.gridSnapEnabled') : t('bpmnDesigner.messages.gridSnapDisabled')
    );
  }, [message, t]);

  const searchMatchesRef = useRef<SearchMatch[]>([]);
  const activeSearchIdRef = useRef<string | null>(null);

  /** 只撤掉搜索高亮 marker，命中列表与定位状态由调用方决定是否清空 */
  const clearSearchMarkers = useCallback(() => {
    const modeler = modelerRef.current;
    const ids = markedSearchIdsRef.current;
    markedSearchIdsRef.current = [];
    activeSearchIdRef.current = null;
    if (!modeler || ids.length === 0) return;
    try {
      const canvas = modeler.get('canvas') as { removeMarker: (id: string, cls: string) => void };
      ids.forEach(id => {
        canvas.removeMarker(id, SEARCH_HIT_MARKER);
        canvas.removeMarker(id, SEARCH_ACTIVE_MARKER);
      });
    } catch {
      // 画布已销毁时 marker 随 DOM 一起消失
    }
  }, []);

  // 搜索：输入时仅过滤+高亮，回车/点击结果后再定位（避免每击键全选+缩放跳变）
  const applySearch = useCallback((keyword: string) => {
    clearSearchMarkers();
    const modeler = modelerRef.current;
    const normalized = keyword.trim().toLowerCase();
    if (!modeler || !normalized) {
      setSearchMatches([]);
      searchMatchesRef.current = [];
      setSearchActiveIndex(-1);
      return;
    }

    let matches: SearchMatch[] = [];
    try {
      const elementRegistry = modeler.get('elementRegistry') as {
        filter: (fn: (element: CanvasElement) => boolean) => CanvasElement[];
      };
      matches = elementRegistry
        .filter(element => {
          if (!isSearchableElement(element)) return false;
          const name = typeof element.businessObject?.name === 'string'
            ? element.businessObject.name.toLowerCase()
            : '';
          const elementType = element.type || '';
          const typeTerms = typeSearchTerms(elementType, formatElementType(elementType, tRef.current));
          return (
            name.includes(normalized) ||
            element.id.toLowerCase().includes(normalized) ||
            typeTerms.some(term => term.includes(normalized))
          );
        })
        .map(element => {
          const name = typeof element.businessObject?.name === 'string' ? element.businessObject.name : '';
          return {
            id: element.id,
            name: name || element.id,
            typeLabel: formatElementType(element.type || '', tRef.current),
          };
        });
    } catch {
      setSearchMatches([]);
      searchMatchesRef.current = [];
      setSearchActiveIndex(-1);
      messageRef.current.error(tRef.current('bpmnDesigner.messages.searchFailed'));
      return;
    }

    setSearchMatches(matches);
    searchMatchesRef.current = matches;
    setSearchActiveIndex(-1);

    if (matches.length > 0) {
      markedSearchIdsRef.current = matches.map(match => match.id);
      try {
        const canvas = modeler.get('canvas') as { addMarker: (id: string, cls: string) => void };
        markedSearchIdsRef.current.forEach(id => canvas.addMarker(id, SEARCH_HIT_MARKER));
      } catch {
        // marker 失败只影响高亮，命中列表仍然可用，不打断搜索
      }
    }
  }, [clearSearchMarkers]);

  // 关键字或语言变化后重算命中；命令栈变化由 initializeModeler 内的监听器通过 ref 触发
  useEffect(() => {
    searchKeywordRef.current = searchKeyword;
    rerunSearchRef.current = () => applySearch(searchKeywordRef.current);
    applySearch(searchKeyword);
  }, [searchKeyword, t, applySearch]);

  /** 定位元素：选中并平移视口居中（不改变缩放比例）；返回是否命中现存元素 */
  const focusElement = useCallback((elementId: string): boolean => {
    const modeler = modelerRef.current;
    if (!modeler) return false;
    try {
      const elementRegistry = modeler.get('elementRegistry') as {
        get: (id: string) => CanvasElement | undefined;
      };
      const selection = modeler.get('selection') as { select: (elements: CanvasElement[]) => void };
      const canvas = modeler.get('canvas') as {
        viewbox: (vb?: unknown) => { x: number; y: number; width: number; height: number };
      };

      const el = elementRegistry.get(elementId);
      if (!el) return false;
      selection.select([el]);

      // 子流程内元素的 x/y 相对父容器，只有 absoluteMidpoint 对容器内外都成立
      const midpoint = el.absoluteMidpoint
        ?? (typeof el.x === 'number' && typeof el.width === 'number'
          ? { x: el.x + el.width / 2, y: (el.y ?? 0) + (el.height ?? 0) / 2 }
          : undefined);
      if (!midpoint) return true;

      const viewbox = canvas.viewbox();
      canvas.viewbox({
        x: midpoint.x - viewbox.width / 2,
        y: midpoint.y - viewbox.height / 2,
        width: viewbox.width,
        height: viewbox.height,
      });
      return true;
    } catch {
      messageRef.current.error(tRef.current('bpmnDesigner.messages.searchLocateFailed'));
      return false;
    }
  }, []);

  /** 在命中集合内循环定位；元素已被删除时重算而不是静默失败 */
  const focusMatchAt = useCallback((index: number) => {
    const matches = searchMatchesRef.current;
    if (matches.length === 0) return;
    const nextIndex = ((index % matches.length) + matches.length) % matches.length;
    const match = matches[nextIndex];
    if (!focusElement(match.id)) {
      messageRef.current.warning(tRef.current('bpmnDesigner.messages.searchElementGone'));
      rerunSearchRef.current();
      return;
    }

    const modeler = modelerRef.current;
    if (modeler) {
      try {
        const canvas = modeler.get('canvas') as {
          addMarker: (id: string, cls: string) => void;
          removeMarker: (id: string, cls: string) => void;
        };
        if (activeSearchIdRef.current && activeSearchIdRef.current !== match.id) {
          canvas.removeMarker(activeSearchIdRef.current, SEARCH_ACTIVE_MARKER);
        }
        canvas.addMarker(match.id, SEARCH_ACTIVE_MARKER);
        activeSearchIdRef.current = match.id;
      } catch {
        // 高亮失败不影响定位本身
      }
    }
    setSearchActiveIndex(nextIndex);
  }, [focusElement]);

  const closeSearch = useCallback(() => {
    setSearchOpen(false);
    setSearchKeyword('');
    clearSearchMarkers();
  }, [clearSearchMarkers]);

  /** 在命中集合内前进一步；尚未定位时向上从最后一个命中开始，向下从第一个开始 */
  const stepSearch = useCallback(
    (delta: 1 | -1) => {
      if (searchMatchesRef.current.length === 0) return;
      const from = searchActiveIndex < 0 && delta < 0 ? 0 : searchActiveIndex;
      focusMatchAt(from + delta);
    },
    [focusMatchAt, searchActiveIndex]
  );

  const openSearch = useCallback(() => {
    setSearchOpen(true);
    // 面板可能刚挂载，等下一帧再聚焦；已打开时重复 Ctrl+F 也重新聚焦并全选关键字
    requestAnimationFrame(() => {
      searchInputRef.current?.focus();
      searchInputRef.current?.select();
    });
  }, []);

  const handleSearchKeyDown = (event: React.KeyboardEvent<HTMLInputElement>) => {
    if (event.nativeEvent.isComposing || event.keyCode === 229) return;
    if (event.key === 'Escape') {
      event.preventDefault();
      closeSearch();
      return;
    }
    if (event.key === 'ArrowDown' || (event.key === 'Enter' && !event.shiftKey)) {
      event.preventDefault();
      stepSearch(1);
      return;
    }
    if (event.key === 'ArrowUp' || (event.key === 'Enter' && event.shiftKey)) {
      event.preventDefault();
      stepSearch(-1);
    }
  };

  // 验证流程
  const handleValidate = useCallback(async () => {
    if (!modelerRef.current) return [];
    const elementRegistry = modelerRef.current.get('elementRegistry') as {
      filter: (fn: (element: any) => boolean) => any[];
    };

    const errors: any[] = [];

    // 检查流程是否有开始和结束事件
    const startEvents = elementRegistry.filter(el => el.type === 'bpmn:StartEvent');
    const endEvents = elementRegistry.filter(el => el.type === 'bpmn:EndEvent');

    if (startEvents.length === 0) {
      errors.push({ type: 'error', message: t('bpmnDesigner.messages.missingStartEvent') });
    }

    if (endEvents.length === 0) {
      errors.push({ type: 'error', message: t('bpmnDesigner.messages.missingEndEvent') });
    }

    // 检查用户任务是否有配置
    const userTasks = elementRegistry.filter(el => el.type === 'bpmn:UserTask');
    userTasks.forEach(task => {
      const bo = task.businessObject;
      if (!bo.assignee && !bo.candidateUsers && !bo.candidateGroups) {
        errors.push({
          type: 'warning',
          message: t('bpmnDesigner.messages.userTaskNoConfig', { name: bo.name || task.id }),
          elementId: task.id,
          elementType: task.type,
          elementName: bo.name || task.id,
        });
      }
    });

    // 检查服务任务是否有配置
    const serviceTasks = elementRegistry.filter(el => el.type === 'bpmn:ServiceTask');
    serviceTasks.forEach(task => {
      const bo = task.businessObject;
      const operationRef = readReferenceId(bo, 'operationRef');
      if (!bo.implementation && !operationRef) {
        errors.push({
          type: 'warning',
          message: t('bpmnDesigner.messages.serviceTaskNoConfig', { name: bo.name || task.id }),
          elementId: task.id,
          elementType: task.type,
          elementName: bo.name || task.id,
        });
      }
      const implementation = bo.implementation || operationRef;
      // 保留历史值兼容已有流程；新增 webhook_task/generic_task 对齐下拉真实写入的 handler 名。
      const supported = new Set(['webhook', 'webhook_task', 'cc_handler', 'ticket_handler', 'change_handler', 'incident_handler', 'service_request_handler', 'notification_handler', 'approval_handler', 'generic_handler', 'generic_task']);
      if (implementation && !supported.has(implementation)) {
        errors.push({
          type: 'error',
          message: `服务任务 ${bo.name || task.id} 的处理器“${implementation}”未注册，当前不可发布`,
          elementId: task.id,
          elementType: task.type,
          elementName: bo.name || task.id,
        });
      }
    });

    elementRegistry.filter(el => el.type === 'bpmn:ScriptTask').forEach(task => {
      errors.push({
        type: 'error',
        message: `脚本任务 ${task.businessObject?.name || task.id} 尚无隔离执行器，当前不可发布`,
        elementId: task.id,
        elementType: task.type,
        elementName: task.businessObject?.name || task.id,
      });
    });

    // 检查网关是否有默认分支和条件
    const gateways = elementRegistry.filter(el => el.type.includes('Gateway'));
    gateways.forEach(gateway => {
      const bo = gateway.businessObject;
      const outgoing = gateway.outgoing || [];

      if (bo.$type === 'bpmn:ExclusiveGateway' && outgoing.length > 1 && !bo.default) {
        errors.push({
          type: 'warning',
          message: t('bpmnDesigner.messages.gatewayNoDefault', { name: bo.name || gateway.id }),
          elementId: gateway.id,
          elementType: gateway.type,
          elementName: bo.name || gateway.id,
        });
      }

      // 检查输出流是否有条件
      outgoing.forEach((flow: any) => {
        if (!flow.conditionExpression && outgoing.length > 1) {
          errors.push({
            type: 'warning',
            message: t('bpmnDesigner.messages.flowNoCondition', { name: bo.name || gateway.id, flowId: flow.id }),
            elementId: flow.id,
            elementType: flow.type,
            elementName: flow.name || flow.id,
          });
        }
      });
    });

    // 连通性规则（起止连线完备 / 悬空连线 / 不可达节点 / generic Task）此前只存在于
    // localValidation.ts 且仅有单测调用，生产校验从未接入。这里从 elementRegistry
    // 提取轻量视图并合并，确保用户画出不可达节点也能被校验发现。
    const connectivityElements: ConnectivityElement[] = elementRegistry
      .filter(() => true)
      .map((el: any) => ({
        id: el.id,
        type: el.type,
        name: el.businessObject?.name,
        // 连通性遍历从顺序流本身读取端点，节点的入线和出线仅用于完整性检查。
        source: el.source ? { id: el.source.id } : null,
        target: el.target ? { id: el.target.id } : null,
        incoming: (el.incoming || []).map((flow: any) => ({
          id: flow.id,
          source: flow.source ? { id: flow.source.id } : null,
        })),
        outgoing: (el.outgoing || []).map((flow: any) => ({
          id: flow.id,
          target: flow.target ? { id: flow.target.id } : null,
        })),
      }));
    errors.push(...buildConnectivityIssues(connectivityElements, t));

    // 显示验证结果
    if (errors.length === 0) {
      message.success(t('bpmnDesigner.messages.validationPassed'));
    } else {
      const errorCount = errors.filter(e => e.type === 'error').length;
      const warningCount = errors.filter(e => e.type === 'warning').length;
      message.warning(t('bpmnDesigner.messages.validationResult', { errors: errorCount, warnings: warningCount }));
    }

    return errors;
  }, [message, t]);

  /**
   * 供父组件调用：把面板当前值按画布真实值刷新。
   * 写入后必须 resync，否则面板显示的是“请求写入的值”，
   * 未声明属性被 moddle 丢弃时看起来也像成功。
   */
  const resyncSelection = useCallback(() => {
    const modeler = modelerRef.current;
    const cb = onSelectionChangeRef.current;
    if (!modeler || !cb) return;
    try {
      const selection = modeler.get('selection') as { get: () => LiveElement[] };
      const el = (selection.get() || [])[0];
      cb(el ? buildNodeSelection(el) : null);
    } catch (err) {
      console.error('Resync selection failed:', err);
    }
  }, []);

  /**
   * 供父组件调用：修改当前 BPMN 元素的属性。
   * 通过 modeling.updateProperties 走命令栈，会触发 commandStack.changed，
   * 进而通过 saveXML 把最新的 XML 推回父组件。
   */
  const updateElementProperties = useCallback((elementId: string, properties: Record<string, unknown>) => {
    const modeler = modelerRef.current;
    if (!modeler) {
      console.warn('Modeler not ready');
      return false;
    }
    try {
      const elementRegistry = modeler.get('elementRegistry') as {
        get: (id: string) => LiveElement | undefined;
      };
      const element = elementRegistry.get(elementId);
      if (!element) {
        console.warn('Element not found:', elementId);
        return false;
      }

      const normalized = normalizeNodeProperties(properties, {
        moddle: modeler.get('moddle') as unknown as ModdleCreate,
        resolveElement: (id: string) => elementRegistry.get(id),
        currentBusinessObject: element.businessObject as Record<string, unknown> | undefined,
      });
      if (!normalized.ok) {
        messageRef.current.error(normalized.error);
        return false;
      }

      const modeling = modeler.get('modeling') as
        | { updateProperties: (el: LiveElement, props: Record<string, unknown>) => void }
        | undefined;
      if (!modeling) {
        console.warn('Modeling not available');
        return false;
      }
      modeling.updateProperties(element, normalized.properties);
      resyncSelection();
      return true;
    } catch (err) {
      console.error('Failed to update element properties:', err);
      messageRef.current.error(
        `节点属性写入失败：${err instanceof Error ? err.message : String(err)}`
      );
      return false;
    }
  }, [resyncSelection]);

  /**
   * 供父组件调用：触发 fit-viewport（节点改变或初始加载后可用）
   */
  const fitViewport = useCallback(() => {
    if (!modelerRef.current) return;
    try {
      const canvas = modelerRef.current.get('canvas') as { zoom: (level: string) => void };
      canvas?.zoom('fit-viewport');
    } catch (err) {
      messageRef.current.error(tRef.current('bpmnDesigner.buttons.zoomFailed'));
    }
  }, []);

  /**
   * 供父组件调用：获取当前XML
   */
  const getXML = useCallback(async () => {
    if (!modelerRef.current) return null;
    try {
      const result = await modelerRef.current.saveXML({ format: true });
      reportSerializeError(null);
      return result.xml || null;
    } catch (err) {
      console.error('Failed to get XML:', err);
      reportSerializeError(err instanceof Error ? err.message : String(err));
      return null;
    }
  }, [reportSerializeError]);

  /**
   * 供父组件调用：用外部 XML 命令式替换画布内容（AI 生成流程 / 套用模板）。
   *
   * 为什么需要命令式入口：父组件改 currentXML 再靠 [xml] effect 导入，中间存在
   * emittedXmlRef/lastPropXmlRef 的回环判定与 modeler 初始化时序；若判定命中，
   * 外部流程就"应用了但画布没变"。这里直接对 modeler 换图，成功与否同步返回。
   *
   * 换图后通过 onChange 把补全 DI 后的 XML 回传父组件，并占用两个回环 ref，
   * 使父组件的 setState 回传被识别为回环、不再二次导入。
   */
  const importXML = useCallback(async (nextXML: string): Promise<boolean> => {
    const modeler = modelerRef.current;
    if (!modeler || !nextXML) return false;

    const token = ++importTokenRef.current;
    try {
      await modeler.importXML(nextXML);
      if (token !== importTokenRef.current || modelerRef.current !== modeler) return false;

      // 与 [xml] effect 一致：AI/模板 XML 常缺 BPMNDI，saveXML 让 moddle writer
      // 补全默认坐标，保证渲染且后续保存得到完整 DI。
      let normalized: string | null = nextXML;
      try {
        const saved = await modeler.saveXML({ format: true });
        if (saved && typeof saved.xml === 'string' && saved.xml.length > 0) {
          normalized = saved.xml;
        }
      } catch (saveErr) {
        console.error('Failed to normalize XML after imperative import:', saveErr);
      }

      const finalXml = normalized ?? nextXML;
      // 先占回环 ref，父组件收到 onChange 后回传同一份 XML 时不会再触发导入。
      emittedXmlRef.current = finalXml;
      lastPropXmlRef.current = finalXml;
      latestPropXMLRef.current = finalXml;

      try {
        const canvas = modeler.get('canvas') as { zoom: (level?: string) => number };
        canvas.zoom('fit-viewport');
      } catch (err) {
        console.error('Failed to fit viewport after imperative import:', err);
      }

      setCurrentXML(finalXml);
      setCanUndo(false);
      setCanRedo(false);
      rerunSearchRef.current();
      reportSerializeError(null);
      if (normalized) onChangeRef.current?.(normalized);
      return true;
    } catch (err) {
      if (token !== importTokenRef.current) return false;
      console.error('Failed to import XML:', err);
      const detail = err instanceof Error ? err.message : String(err);
      messageRef.current.error(`${tRef.current('bpmnDesigner.messages.importFailed')}: ${detail}`);
      return false;
    }
  }, [reportSerializeError]);

  /**
   * 供父组件调用：验证流程
   */
  const validate = useCallback(async () => {
    return handleValidate();
  }, [handleValidate]);

  /**
   * 供父组件调用：选中并居中指定元素，返回画布上是否真的存在该元素。
   * 校验面板的 issue 可能来自后端 lint，元素 id 未必存在于当前草稿，
   * 静默失败会让「已定位」提示变成假信息。
   */
  const selectElement = useCallback(
    (elementId: string): boolean => {
      if (!modelerRef.current) return false;
      return focusElement(elementId);
    },
    [focusElement]
  );

  // 暴露命令式 API 给父组件
  useEffect(() => {
    if (apiRef) {
      apiRef.current = { updateElementProperties, fitViewport, getXML, validate, selectElement, importXML, resyncSelection };
    }
  }, [apiRef, updateElementProperties, fitViewport, getXML, validate, selectElement, importXML, resyncSelection]);

  // 键盘快捷键处理
  useEffect(() => {
    const handleKeyDown = (e: KeyboardEvent) => {
      if (e.isComposing || e.keyCode === 229) return;
      const mod = e.ctrlKey || e.metaKey;
      const key = e.key.toLowerCase();

      // Ctrl/Cmd + F: 打开/聚焦节点搜索（先于只读判断，只读画布同样需要定位节点）
      if (mod && key === 'f') {
        e.preventDefault();
        openSearch();
        return;
      }

      if (readOnly) return;

      // Ctrl/Cmd + S: 保存（任何焦点下都生效，避免浏览器默认"保存网页"）
      if (mod && key === 's') {
        e.preventDefault();
        void handleSave();
        return;
      }

      // 输入框内不劫持其余快捷键（避免影响正常输入/复制粘贴）
      if (isEditableTarget(e.target)) return;

      // Ctrl/Cmd + Z: 撤销
      if (mod && key === 'z' && !e.shiftKey) {
        e.preventDefault();
        handleUndo();
        return;
      }

      // Ctrl/Cmd + Y / Ctrl/Cmd + Shift + Z: 重做
      if ((mod && key === 'y') || (mod && e.shiftKey && key === 'z')) {
        e.preventDefault();
        handleRedo();
        return;
      }

      // Delete / Backspace: 删除选中元素
      if (e.key === 'Delete' || e.key === 'Backspace') {
        if (selectedElementsRef.current.length === 0) return;
        e.preventDefault();
        handleDelete();
        return;
      }

      // Ctrl/Cmd + A: 全选
      if (mod && key === 'a') {
        e.preventDefault();
        handleSelectAll();
        return;
      }

      // Ctrl/Cmd + C: 复制
      if (mod && key === 'c') {
        if (selectedElementsRef.current.length === 0) return;
        e.preventDefault();
        handleCopy();
        return;
      }

      // Ctrl/Cmd + V: 粘贴
      if (mod && key === 'v') {
        e.preventDefault();
        handlePaste();
        return;
      }
    };

    window.addEventListener('keydown', handleKeyDown);
    return () => window.removeEventListener('keydown', handleKeyDown);
  }, [readOnly, handleSave, handleUndo, handleRedo, handleDelete, handleSelectAll, handleCopy, handlePaste, openSearch]);

  // 对齐菜单
  const alignMenuItems: MenuProps['items'] = [
    {
      key: 'left',
      icon: <AlignLeft size={14} />,
      label: t('bpmnDesigner.buttons.alignLeft'),
      onClick: () => handleAlign('left'),
      disabled: selectedElements.length < 2 || readOnly
    },
    {
      key: 'center',
      icon: <AlignCenter size={14} />,
      label: t('bpmnDesigner.buttons.alignCenter'),
      onClick: () => handleAlign('center'),
      disabled: selectedElements.length < 2 || readOnly
    },
    {
      key: 'right',
      icon: <AlignRight size={14} />,
      label: t('bpmnDesigner.buttons.alignRight'),
      onClick: () => handleAlign('right'),
      disabled: selectedElements.length < 2 || readOnly
    },
    {
      type: 'divider'
    },
    {
      key: 'top',
      icon: <PanelTop size={14} />,
      label: t('bpmnDesigner.buttons.alignTop'),
      onClick: () => handleAlign('top'),
      disabled: selectedElements.length < 2 || readOnly
    },
    {
      key: 'middle',
      icon: <Rows2 size={14} />,
      label: t('bpmnDesigner.buttons.alignMiddle'),
      onClick: () => handleAlign('middle'),
      disabled: selectedElements.length < 2 || readOnly
    },
    {
      key: 'bottom',
      icon: <PanelBottom size={14} />,
      label: t('bpmnDesigner.buttons.alignBottom'),
      onClick: () => handleAlign('bottom'),
      disabled: selectedElements.length < 2 || readOnly
    }
  ];

  // 分布菜单
  const distributeMenuItems: MenuProps['items'] = [
    {
      key: 'horizontal',
      icon: <AlignHorizontalDistributeCenter size={14} />,
      label: t('bpmnDesigner.buttons.distributeHorizontal'),
      onClick: () => handleDistribute('horizontal'),
      disabled: selectedElements.length < 3 || readOnly
    },
    {
      key: 'vertical',
      icon: <AlignVerticalDistributeCenter size={14} />,
      label: t('bpmnDesigner.buttons.distributeVertical'),
      onClick: () => handleDistribute('vertical'),
      disabled: selectedElements.length < 3 || readOnly
    }
  ];

  // 设置菜单
  const settingsMenuItems: MenuProps['items'] = [
    {
      key: 'grid',
      icon: <Grid size={14} />,
      label: showGrid ? t('bpmnDesigner.buttons.hideGrid') : t('bpmnDesigner.buttons.showGrid'),
      onClick: toggleGrid
    },
    {
      key: 'snap',
      icon: <Grid size={14} />,
      label: snapToGrid ? t('bpmnDesigner.buttons.disableSnap') : t('bpmnDesigner.buttons.enableSnap'),
      onClick: toggleSnapToGrid
    },
    {
      type: 'divider'
    },
    {
      key: 'validate',
      icon: <Bug size={14} />,
      label: t('bpmnDesigner.buttons.validateFlow'),
      onClick: handleValidate
    }
  ];

  const hasSearchKeyword = searchKeyword.trim().length > 0;

  return (
    <div style={{ display: 'flex', height, border: '1px solid #d9d9d9', borderRadius: '6px', position: 'relative' }}>
      {/* 工具栏 */}
      <div
        style={{
          width: 48,
          borderRight: '1px solid #d9d9d9',
          background: '#f5f5f5',
          display: 'flex',
          flexDirection: 'column',
          alignItems: 'center',
          padding: '8px 0',
          gap: 4,
        }}
      >
        <Tooltip title={t('bpmnDesigner.buttons.saveShortcut')} placement="right">
          <Button aria-label={t('bpmnDesigner.buttons.saveShortcut')} type="text" icon={<Save size={18} />} onClick={handleSave} disabled={readOnly} />
        </Tooltip>
        {onDeploy && (
          <Tooltip title={t('bpmnDesigner.buttons.deploy')} placement="right">
            <Button
              aria-label={t('bpmnDesigner.buttons.deploy')}
              type="text"
              icon={<PlayCircle size={18} />}
              onClick={handleDeploy}
              disabled={readOnly}
            />
          </Tooltip>
        )}
        <Tooltip title={t('bpmnDesigner.buttons.undoShortcut')} placement="right">
          <Button
            aria-label={t('bpmnDesigner.buttons.undoShortcut')}
            type="text"
            icon={<Undo size={18} />}
            onClick={handleUndo}
            disabled={readOnly || !canUndo}
          />
        </Tooltip>
        <Tooltip title={t('bpmnDesigner.buttons.redoShortcut')} placement="right">
          <Button
            aria-label={t('bpmnDesigner.buttons.redoShortcut')}
            type="text"
            icon={<Redo size={18} />}
            onClick={handleRedo}
            disabled={readOnly || !canRedo}
          />
        </Tooltip>

        <div style={{ height: 1, width: '80%', background: '#e8e8e8', margin: '8px 0' }} />

        <Tooltip title={t('bpmnDesigner.buttons.copyShortcut')} placement="right">
          <Button
            aria-label={t('bpmnDesigner.buttons.copyShortcut')}
            type="text"
            icon={<Copy size={18} />}
            onClick={handleCopy}
            disabled={readOnly || selectedElements.length === 0}
          />
        </Tooltip>
        <Tooltip title={t('bpmnDesigner.buttons.pasteShortcut')} placement="right">
          <Button
            aria-label={t('bpmnDesigner.buttons.pasteShortcut')}
            type="text"
            icon={<ClipboardPaste size={18} />}
            onClick={handlePaste}
            disabled={readOnly}
          />
        </Tooltip>
        <Tooltip title={t('bpmnDesigner.buttons.selectAllShortcut')} placement="right">
          <Button
            aria-label={t('bpmnDesigner.buttons.selectAllShortcut')}
            type="text"
            icon={<ListChecks size={18} />}
            onClick={handleSelectAll}
            disabled={readOnly}
          />
        </Tooltip>
        <Tooltip title={t('bpmnDesigner.buttons.deleteShortcut')} placement="right">
          <Button
            aria-label={t('bpmnDesigner.buttons.deleteShortcut')}
            type="text"
            icon={<Trash2 size={18} />}
            onClick={handleDelete}
            disabled={readOnly || selectedElements.length === 0}
            danger
          />
        </Tooltip>

        <div style={{ height: 1, width: '80%', background: '#e8e8e8', margin: '8px 0' }} />

        <Dropdown menu={{ items: alignMenuItems }} placement="bottomRight" trigger={['click']}>
          <Tooltip title={t('bpmnDesigner.buttons.align')} placement="right">
            <Button aria-label={t('bpmnDesigner.buttons.align')} type="text" icon={<AlignLeft size={18} />} disabled={selectedElements.length < 2 || readOnly} />
          </Tooltip>
        </Dropdown>

        <Dropdown menu={{ items: distributeMenuItems }} placement="bottomRight" trigger={['click']}>
          <Tooltip title={t('bpmnDesigner.buttons.distribute')} placement="right">
          <Button aria-label={t('bpmnDesigner.buttons.distribute')} type="text" icon={<AlignHorizontalDistributeCenter size={18} />} disabled={selectedElements.length < 3 || readOnly} />
          </Tooltip>
        </Dropdown>

        <Tooltip title={t('bpmnDesigner.buttons.searchShortcut')} placement="right">
          <Button
            aria-label={t('bpmnDesigner.buttons.searchShortcut')}
            type="text"
            icon={<Search size={18} />}
            onClick={openSearch}
          />
        </Tooltip>

        <div style={{ flex: 1 }} />

        <Dropdown menu={{ items: settingsMenuItems }} placement="bottomRight" trigger={['click']}>
          <Tooltip title={t('bpmnDesigner.buttons.settings')} placement="right">
            <Button type="text" aria-label={t('bpmnDesigner.buttons.settings')} icon={<Settings size={18} />} />
          </Tooltip>
        </Dropdown>

        <Tooltip title={t('bpmnDesigner.buttons.exportSvg')} placement="right">
          <Button aria-label={t('bpmnDesigner.buttons.exportSvg')} type="text" icon={<Download size={18} />} onClick={handleExportSVG} />
        </Tooltip>
        <Tooltip title={t('bpmnDesigner.buttons.exportBpmn')} placement="right">
          <Button aria-label={t('bpmnDesigner.buttons.exportBpmn')} type="text" icon={<FileJson size={18} />} onClick={handleExportXML} />
        </Tooltip>
        <label>
          <input
            type="file"
            accept=".bpmn,.xml"
            style={{ display: 'none' }}
            onChange={handleImportXML}
          />
          <Tooltip title={t('bpmnDesigner.buttons.importBpmn')} placement="right">
            <Button aria-label={t('bpmnDesigner.buttons.importBpmn')} type="text" icon={<Upload size={18} />} />
          </Tooltip>
        </label>
      </div>

      {/* BPMN 图 */}
      <div ref={containerRef} style={{ flex: 1, position: 'relative' }} />

      {/* 画布顶部浮层：搜索面板与序列化阻断提示按顺序堆叠，避免互相遮挡 */}
      <div style={{
        position: 'absolute',
        top: 16,
        left: '50%',
        transform: 'translateX(-50%)',
        display: 'flex',
        flexDirection: 'column',
        alignItems: 'center',
        gap: 8,
        zIndex: 10,
      }}>
        {searchOpen && (
          <div
            role="search"
            aria-label={t('bpmnDesigner.buttons.searchShortcut')}
            style={{
              width: 340,
              background: 'white',
              borderRadius: 6,
              boxShadow: '0 2px 8px rgba(0,0,0,0.15)',
            }}
          >
            <div style={{ display: 'flex', alignItems: 'center', gap: 2, padding: 4 }}>
              <Input
                ref={searchInputRef}
                id="bpmn-search-input"
                aria-label={t('bpmnDesigner.buttons.searchPlaceholder')}
                placeholder={t('bpmnDesigner.buttons.searchPlaceholder')}
                prefix={<Search size={14} />}
                allowClear
                size="small"
                value={searchKeyword}
                onChange={e => setSearchKeyword(e.target.value)}
                onKeyDown={handleSearchKeyDown}
                style={{ flex: 1, minWidth: 0 }}
              />
              <span
                aria-live="polite"
                style={{
                  minWidth: 52,
                  textAlign: 'center',
                  fontSize: 12,
                  color: hasSearchKeyword && searchMatches.length === 0 ? '#d4380d' : '#8c8c8c',
                }}
              >
                {!hasSearchKeyword
                  ? '—'
                  : searchActiveIndex >= 0
                    ? t('bpmnDesigner.messages.searchHitPosition', {
                        current: searchActiveIndex + 1,
                        total: searchMatches.length,
                      })
                    : t('bpmnDesigner.messages.searchHitTotal', { total: searchMatches.length })}
              </span>
              <Tooltip title={t('bpmnDesigner.buttons.searchPrev')}>
                <Button
                  aria-label={t('bpmnDesigner.buttons.searchPrev')}
                  type="text"
                  size="small"
                  icon={<ChevronUp size={14} />}
                  disabled={searchMatches.length === 0}
                  onClick={() => stepSearch(-1)}
                />
              </Tooltip>
              <Tooltip title={t('bpmnDesigner.buttons.searchNext')}>
                <Button
                  aria-label={t('bpmnDesigner.buttons.searchNext')}
                  type="text"
                  size="small"
                  icon={<ChevronDown size={14} />}
                  disabled={searchMatches.length === 0}
                  onClick={() => stepSearch(1)}
                />
              </Tooltip>
              <Tooltip title={t('bpmnDesigner.buttons.searchClose')}>
                <Button
                  aria-label={t('bpmnDesigner.buttons.searchClose')}
                  type="text"
                  size="small"
                  icon={<X size={14} />}
                  onClick={closeSearch}
                />
              </Tooltip>
            </div>

            {hasSearchKeyword && searchMatches.length === 0 && (
              <div style={{ padding: '8px 12px', fontSize: 12, color: '#8c8c8c' }}>
                {t('bpmnDesigner.messages.searchNoMatch')}
              </div>
            )}

            {searchMatches.length > 0 && (
              <ul
                role="listbox"
                aria-label={t('bpmnDesigner.messages.searchHitTotal', { total: searchMatches.length })}
                style={{
                  maxHeight: 200,
                  overflowY: 'auto',
                  margin: 0,
                  padding: 0,
                  listStyle: 'none',
                  borderTop: '1px solid #f0f0f0',
                }}
              >
                {searchMatches.map((match, index) => (
                  <li
                    key={match.id}
                    role="option"
                    aria-selected={index === searchActiveIndex}
                    onClick={() => focusMatchAt(index)}
                    style={{
                      display: 'flex',
                      alignItems: 'center',
                      justifyContent: 'space-between',
                      gap: 8,
                      padding: '6px 12px',
                      fontSize: 12,
                      cursor: 'pointer',
                      background: index === searchActiveIndex ? '#e6f4ff' : undefined,
                    }}
                  >
                    <span style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
                      {match.name}
                    </span>
                    <span style={{ color: '#8c8c8c', flexShrink: 0 }}>{match.typeLabel}</span>
                  </li>
                ))}
              </ul>
            )}
          </div>
        )}

        {/* 序列化失败期间保存已被阻断，必须显式告知原因 */}
        {serializeError && (
          <Alert
            type="error"
            showIcon
            title="流程无法序列化，保存已阻断"
            description={`${serializeError}。请撤销最近一次属性修改，或改用该节点支持的配置项后再保存。`}
            style={{ width: 460, maxWidth: '86vw' }}
          />
        )}
      </div>

      {/* 缩放控制 */}
      <div
        style={{
          position: 'absolute',
          bottom: 16,
          right: 16,
          display: 'flex',
          gap: 4,
          background: 'white',
          padding: 4,
          borderRadius: 6,
          boxShadow: '0 2px 8px rgba(0,0,0,0.15)',
        }}
      >
        <Tooltip title={t('bpmnDesigner.buttons.zoomOut')}>
          <Button
            aria-label={t('bpmnDesigner.buttons.zoomOut')}
            type="text"
            size="small"
            icon={<ZoomOut size={16} />}
            disabled={zoom <= 0.2}
            onClick={() => handleZoom(-0.1)}
          />
        </Tooltip>
        <Tooltip title={t('bpmnDesigner.buttons.originalSize')}>
          <Button
            type="text"
            size="small"
            className="min-w-14 tabular-nums"
            aria-label={t('bpmnDesigner.buttons.originalSize')}
            onClick={() => handleZoom('original')}
          >
            {Math.round(zoom * 100)}%
          </Button>
        </Tooltip>
        <Tooltip title={t('bpmnDesigner.buttons.zoomIn')}>
          <Button
            aria-label={t('bpmnDesigner.buttons.zoomIn')}
            type="text"
            size="small"
            icon={<ZoomIn size={16} />}
            disabled={zoom >= 4}
            onClick={() => handleZoom(0.1)}
          />
        </Tooltip>
        <Tooltip title={t('bpmnDesigner.buttons.fit')}>
          <Button
            aria-label={t('bpmnDesigner.buttons.fit')}
            type="text"
            size="small"
            icon={<Maximize size={16} />}
            onClick={handleZoomReset}
          />
        </Tooltip>
      </div>

      {/* 选中信息 */}
      {selectedElements.length > 0 && (
        <div style={{
          position: 'absolute',
          bottom: 16,
          left: 16,
          background: 'rgba(0, 0, 0, 0.6)',
          color: 'white',
          padding: '4px 12px',
          borderRadius: '4px',
          fontSize: '12px'
        }}>
          {t('bpmnDesigner.messages.elementsSelected', { count: selectedElements.length })}
        </div>
      )}
    </div>
  );
};

export default BPMNDesigner;
