'use client';

import { useAuthStore } from '@/lib/store/auth-store';
import React, { useEffect, useState } from 'react';
import {
  Card, Table, Tag, Button, Space, Modal, Form, Input, InputNumber, Switch, Tabs, App, Drawer,
  Typography, Empty, Alert, Tooltip,
} from 'antd';
import { Plus, RotateCcw, CheckCircle, XCircle, Plug, Send, Power } from 'lucide-react';
import { PageContainer } from '@/app/components/PageContainer';
import type {
  ConnectorManifest, ConnectorConfig, ConnectorHealth, SendConnectorMessageRequest,
} from '@/lib/services/connector-service';
import connectorService from '@/lib/services/connector-service';
import { useI18n } from '@/lib/i18n/useI18n';

const { Text, Paragraph } = Typography;

type Tab = 'market' | 'instances';

// 各连接器读取 settings 时依赖的键名，用于在启用表单里提示必填项；
// 漏填要到启用后「测试」才会暴露成 `settings.xxx not configured`。
// 后端已对键名风格（snake_case / camelCase）做容错，这里只负责提示。
const REQUIRED_SETTINGS: Record<string, string[]> = {
  console: ['debug_channel'],
  webhook: ['url'],
  feishu: ['callbackInstanceId'],
  dingtalk: ['callbackInstanceId'],
  wecom: ['callbackInstanceId'],
};

export default function ConnectorsAdminPage() {
  const { currentTenant, user } = useAuthStore();
  return <ScopedView key={`${currentTenant?.id ?? user?.tenantId}:${user?.id}`} />;
}

function ScopedView() {
  const { t } = useI18n();
  const { message, modal } = App.useApp();
  const [tab, setTab] = useState<Tab>('market');
  const [market, setMarket] = useState<ConnectorManifest[]>([]);
  const [instances, setInstances] = useState<ConnectorConfig[]>([]);
  const [health, setHealth] = useState<ConnectorHealth[]>([]);
  // 列表初值必须为 true：mount 必定发起首次拉取，初值 false 会让首帧直接渲染
  // 「暂无连接器」的空态（Table 分支根本不渲染，loading 也看不到）。
  const [listLoading, setListLoading] = useState(true);

  const [provisionOpen, setProvisionOpen] = useState(false);
  const [provisionTarget, setProvisionTarget] = useState<ConnectorManifest | null>(null);
  const [sendOpen, setSendOpen] = useState(false);
  const [sendTarget, setSendTarget] = useState<ConnectorConfig | null>(null);
  const [detailOpen, setDetailOpen] = useState(false);
  const [detailTarget, setDetailTarget] = useState<ConnectorManifest | null>(null);
  // 提交中标记：Modal 的 onOk 不会自动 loading（自动 loading 是 Modal.confirm 才有的
  // 行为，见 antd Modal.js 的 handleOk —— 它只调用 onOk 后立刻 onClose）。
  // 没有这个标记时连点两次会提交两次（建两条记录 / 发两次消息）。
  const [submitBusy, setSubmitBusy] = useState(false);

  const [form] = Form.useForm();
  const [sendForm] = Form.useForm();

  const requiredSettingKeys = provisionTarget ? REQUIRED_SETTINGS[provisionTarget.name] || [] : [];

  const loadSeq = React.useRef(0);
  const [healthFailed, setHealthFailed] = useState(false);
  const [loadFailed, setLoadFailed] = useState(false);
  const load = async () => {
    const seq = ++loadSeq.current;
    setListLoading(true);
    try {
      const [m, c, h] = await Promise.all([
        connectorService.list(),
        connectorService.configs(),
        connectorService.health().catch(() => null),
      ]);
      if (seq !== loadSeq.current) return;
      setLoadFailed(false);
      setHealthFailed(h === null);
      setMarket(m);
      setInstances(c);
      setHealth(h || []);
    } catch {
      if (seq !== loadSeq.current) return;
      setLoadFailed(true);
      setMarket([]);
      setInstances([]);
      setHealth([]);
    } finally {
      if (seq === loadSeq.current) setListLoading(false);
    }
  };

  useEffect(() => { load(); }, []);

  const openProvision = (m: ConnectorManifest) => {
    setProvisionTarget(m);
    form.resetFields();
    form.setFieldsValue({ enabled: true, provider: m.provider, imapHost: 'imap.qq.com', imapPort: 993, smtpHost: 'smtp.qq.com', smtpPort: 465, mailbox: 'INBOX', pollIntervalSeconds: 30 });
    setProvisionOpen(true);
  };

  const submitProvision = async () => {
    if (submitBusy) return;
    setSubmitBusy(true);
    if (!provisionTarget) return;
    try {
      const values = await form.validateFields();
      const credentials: Record<string, string> = {};
      const settings: Record<string, unknown> = {};
      if (provisionTarget.name === 'email') {
        credentials.username = values.emailUsername;
        credentials.password = values.emailPassword;
        Object.assign(settings, {
          imapHost: values.imapHost,
          imapPort: values.imapPort,
          smtpHost: values.smtpHost,
          smtpPort: values.smtpPort,
          mailbox: values.mailbox,
          pollIntervalSeconds: values.pollIntervalSeconds,
          debug_channel: values.emailUsername,
        });
      }
      if (typeof values.credText === 'string') {
        values.credText.split('\n').forEach((line: string) => {
          const [k, ...rest] = line.split('=');
          if (k && rest.length) credentials[k.trim()] = rest.join('=').trim();
        });
      }
      if (typeof values.settingText === 'string') {
        values.settingText.split('\n').forEach((line: string) => {
          const [k, ...rest] = line.split('=');
          if (k && rest.length) settings[k.trim()] = rest.join('=').trim();
        });
      }
      await connectorService.provision({
        name: provisionTarget.name,
        provider: values.provider || provisionTarget.provider,
        enabled: values.enabled,
        credentials,
        settings,
      });
      message.success(t('connectors.provision.enableSuccess', { title: provisionTarget.title }));
      setProvisionOpen(false);
      load();
    } catch (e) {
      if ((e as { errorFields?: unknown }).errorFields) return;
      message.error(t('connectors.provision.enableFailed', { msg: (e as Error).message }));
    } finally {
      setSubmitBusy(false);
    }
  };

  const handleRevoke = async (c: ConnectorConfig) => {
    modal.confirm({
      title: t('connectors.revoke.title', { name: c.name }),
      content: t('connectors.revoke.content'),
      okType: 'danger',
      okText: t('connectors.buttons.disable'),
      cancelText: t('common.cancel'),
      onOk: async () => {
        try {
          await connectorService.revoke(c.name);
        } catch (error) {
          message.error('停用连接器失败，请检查权限和连接器状态后重试');
          throw error;
        }
        message.success(t('connectors.revoke.success', { name: c.name }));
        load();
      },
    });
  };

  const handleTest = async (c: ConnectorConfig) => {
    try {
      const r = await connectorService.test(c.name);
      message.success(t('connectors.test.success', { channel: r.channel }));
    } catch (e) {
      message.error(t('connectors.test.failed', { msg: (e as Error).message }));
    }
  };

  const openSend = (c: ConnectorConfig) => {
    setSendTarget(c);
    sendForm.resetFields();
    sendForm.setFieldsValue({ type: 'text', content: t('connectors.send.defaultContent') });
    setSendOpen(true);
  };

  const submitSend = async () => {
    if (submitBusy) return;
    setSubmitBusy(true);
    if (!sendTarget) return;
    try {
      const v = await sendForm.validateFields();
      const payload: SendConnectorMessageRequest = {
        channel: v.channel,
        type: v.type,
        title: v.title,
        content: v.content,
      };
      await connectorService.send(sendTarget.name, payload);
      message.success(t('connectors.send.success', { name: sendTarget.name, channel: v.channel }));
      setSendOpen(false);
    } catch (e) {
      if ((e as { errorFields?: unknown }).errorFields) return;
      message.error(t('connectors.send.failed', { msg: (e as Error).message }));
    } finally {
      setSubmitBusy(false);
    }
  };

  const instanceOf = (m: ConnectorManifest): ConnectorConfig | undefined =>
    instances.find(c => c.name === m.name);

  const healthTag = (r: Pick<ConnectorConfig, 'name' | 'provider'>) => {
    // 健康结果按 name/provider 标识：后端只回本租户实例，
    // 不再把租户号编进 key（此前这里硬编码 `${0}/...`，租户号恒为 1 → 永远取不到值）
    const h = health.find((x) => x.name === r.name && x.provider === r.provider);
    return h ? (
      <Tag color={h.ok ? 'green' : 'red'} icon={h.ok ? <CheckCircle /> : <XCircle />}>
        {h.ok ? t('connectors.status.running') : t('connectors.status.error')}
      </Tag>
    ) : <Tag color="orange">健康状态未知</Tag>;
  };

  const marketColumns = [
    {
      title: t('connectors.columns.name'), dataIndex: 'title', key: 'title', width: 200,
      render: (col: string, r: ConnectorManifest) => (
        <Space orientation="vertical" size={0}>
          <Text strong>{col}</Text>
          <Text type="secondary" style={{ fontSize: 12 }}>{r.name} · v{r.version}</Text>
        </Space>
      ),
    },
    {
      title: t('connectors.columns.type'), dataIndex: 'type', key: 'type', width: 100,
      render: (col: string) => <Tag color={col === 'im' ? 'blue' : col === 'webhook' ? 'cyan' : 'default'}>{col}</Tag>,
    },
    {
      title: t('connectors.columns.provider'), dataIndex: 'provider', key: 'provider', width: 110,
      render: (p: string) => <Tag>{p}</Tag>,
    },
    {
      title: t('connectors.columns.capabilities'), dataIndex: 'capabilities', key: 'capabilities',
      render: (caps: string[]) => (
        <Space wrap size={[4, 4]}>
          {caps.map(c => <Tag key={c} color="geekblue">{c}</Tag>)}
        </Space>
      ),
    },
    {
      title: t('connectors.columns.status'), key: 'status', width: 120,
      render: (_: unknown, r: ConnectorManifest) => {
        const inst = instanceOf(r);
        if (!inst) return <Tag color="default">{t('connectors.status.notEnabled')}</Tag>;
        if (!inst.enabled) return <Tag color="orange">{t('connectors.status.disabled')}</Tag>;
        return healthTag(r);
      },
    },
    {
      title: t('connectors.columns.actions'), key: 'actions', width: 220, fixed: 'right' as const,
      render: (_: unknown, r: ConnectorManifest) => {
        const inst = instanceOf(r);
        return (
          <Space>
            <Button size="small" icon={<Plug />} onClick={() => { setDetailTarget(r); setDetailOpen(true); }}>
              {t('connectors.buttons.detail')}
            </Button>
            {inst ? (
              <>
                <Button size="small" icon={<Send />} onClick={() => openSend(inst)} type="primary" ghost>
                  {t('connectors.buttons.sendMessage')}
                </Button>
                <Button size="small" icon={<Power />} danger onClick={() => handleRevoke(inst)}>
                  {t('connectors.buttons.disable')}
                </Button>
              </>
            ) : (
              <Button size="small" type="primary" icon={<Plus />} onClick={() => openProvision(r)}>
                {t('connectors.buttons.enable')}
              </Button>
            )}
          </Space>
        );
      },
    },
  ];

  const instanceColumns = [
    { title: t('connectors.columns.name'), dataIndex: 'name', key: 'name', width: 140, render: (n: string) => <Text strong>{n}</Text> },
    { title: t('connectors.columns.provider'), dataIndex: 'provider', key: 'provider', width: 110, render: (p: string) => <Tag>{p}</Tag> },
    { title: t('connectors.columns.type'), dataIndex: 'type', key: 'type', width: 100, render: (col: string) => <Tag>{col}</Tag> },
    {
      title: t('connectors.columns.status'), dataIndex: 'enabled', key: 'enabled', width: 100,
      render: (enabled: boolean, instance: ConnectorConfig) => enabled
        ? healthTag(instance)
        : <Tag color="orange">{t('connectors.status.disabled')}</Tag>,
    },
    {
      title: t('connectors.provision.fieldCredentials'), dataIndex: 'credentials', key: 'credentials',
      render: (c?: Record<string, string>) => (
        <Space wrap size={[4, 4]}>
          {c ? Object.keys(c).map(k => <Tag key={k}>{k}</Tag>) : '-'}
        </Space>
      ),
    },
    {
      title: t('connectors.columns.actions'), key: 'actions', width: 220, fixed: 'right' as const,
      render: (_: unknown, r: ConnectorConfig) => (
        <Space>
          <Button size="small" icon={<Send />} onClick={() => openSend(r)} type="primary" ghost>
            {t('connectors.buttons.sendMessage')}
          </Button>
          <Button size="small" icon={<Send />} onClick={() => handleTest(r)}>
            {t('connectors.buttons.test')}
          </Button>
          <Button size="small" icon={<Power />} danger onClick={() => handleRevoke(r)}>
            {t('connectors.buttons.disable')}
          </Button>
        </Space>
      ),
    },
  ];

  return (
    <PageContainer
      header={{
        title: t('connectors.title'),
        breadcrumb: {
          items: [
            { title: t('connectors.breadcrumbHome') },
            { title: t('connectors.breadcrumbCurrent') },
          ],
        },
      }}
      extra={
        <Space>
          <Button icon={<RotateCcw />} onClick={load} loading={listLoading}>
            {t('connectors.buttons.refresh')}
          </Button>
        </Space>
      }
    >
      {(loadFailed || healthFailed) && (
        <Alert type="warning" showIcon
          title={loadFailed ? '连接器列表加载失败' : '未能获取连接器健康状态'}
          action={<Button loading={listLoading} onClick={load}>重新检查</Button>} />
      )}
      <Alert
        type="info"
        showIcon
        style={{ marginBottom: 16 }}
        title={t('connectors.pageDescription')}
        description={t('connectors.description')}
      />

      <Tabs
        activeKey={tab}
        onChange={(k) => setTab(k as Tab)}
        items={[
          {
            key: 'market',
            label: `${t('connectors.tabs.market')} (${market.length})`,
            children: market.length === 0 ? (
              // 加载中不能判定为空：market 还是空数组时首帧会误报「暂无连接器」。
              listLoading ? (
                <Table
                  rowKey="name"
                  loading
                  columns={marketColumns}
                  dataSource={[]}
                  scroll={{ x: 1100 }}
                  pagination={false}
                />
              ) : (
                <Empty description={t('connectors.marketEmpty')} />
              )
            ) : (
              <Table
                rowKey="name"
                loading={listLoading}
                columns={marketColumns}
                dataSource={market}
                scroll={{ x: 1100 }}
                pagination={false}
              />
            ),
          },
          {
            key: 'instances',
            label: `${t('connectors.tabs.configured')} (${instances.length})`,
            children: instances.length === 0 ? (
              // 加载中不能判定为空：instances 还是空数组时首帧会误报「暂无已配置连接器」。
              listLoading ? (
                <Table
                  rowKey="name"
                  loading
                  columns={instanceColumns}
                  dataSource={[]}
                  scroll={{ x: 1000 }}
                  pagination={false}
                />
              ) : (
                <Empty description={t('connectors.configuredEmpty')} />
              )
            ) : (
              <Table
                rowKey="name"
                loading={listLoading}
                columns={instanceColumns}
                dataSource={instances}
                scroll={{ x: 1000 }}
                pagination={false}
              />
            ),
          },
        ]}
      />

      <Modal
        title={provisionTarget ? t('connectors.provision.enableTitle', { title: provisionTarget.title }) : t('connectors.actions.enable')}
        open={provisionOpen}
        onCancel={() => setProvisionOpen(false)}
        confirmLoading={submitBusy}
        onOk={submitProvision}
        width={640}
        okText={t('connectors.actions.enable')}
        cancelText={t('common.cancel')}
      >
        {provisionTarget && (
          <>
            <Paragraph type="secondary">{provisionTarget.description}</Paragraph>
            <Form form={form} layout="vertical">
              <Form.Item name="enabled" label={t('connectors.provision.fieldEnabled')} valuePropName="checked">
                <Switch />
              </Form.Item>
              <Form.Item name="provider" label={t('connectors.provision.fieldProvider')}>
                <Input placeholder={t('connectors.provision.providerPlaceholder')} />
              </Form.Item>
              {provisionTarget.name === 'email' ? <>
                <Alert type="warning" showIcon title="请使用 QQ 邮箱授权码，不要填写登录密码。凭据只会加密保存在服务端，后续不会回显。" style={{ marginBottom: 16 }} />
                <Form.Item name="emailUsername" label="邮箱地址" rules={[{ required: true, type: 'email' }]}><Input autoComplete="off" /></Form.Item>
                <Form.Item name="emailPassword" label="邮箱授权码" rules={[{ required: true }]}><Input.Password autoComplete="new-password" /></Form.Item>
                <Space align="start" wrap>
                  <Form.Item name="imapHost" label="IMAP 主机" rules={[{ required: true }]}><Input /></Form.Item>
                  <Form.Item name="imapPort" label="IMAP 端口" rules={[{ required: true }]}><InputNumber min={1} max={65535} /></Form.Item>
                  <Form.Item name="smtpHost" label="SMTP 主机" rules={[{ required: true }]}><Input /></Form.Item>
                  <Form.Item name="smtpPort" label="SMTP 端口" rules={[{ required: true }]}><InputNumber min={1} max={65535} /></Form.Item>
                </Space>
                <Form.Item name="mailbox" label="收件箱" rules={[{ required: true }]}><Input /></Form.Item>
                <Form.Item name="pollIntervalSeconds" label="轮询间隔（秒）" rules={[{ required: true }]}><InputNumber min={15} /></Form.Item>
              </> : <><Form.Item
                name="credText"
                label={t('connectors.provision.fieldCredentials')}
                tooltip={t('connectors.provision.credentialsTooltip')}
              >
                <Input.TextArea rows={4} placeholder={t('connectors.provision.credentialsPlaceholder')} />
              </Form.Item>
              {requiredSettingKeys.length > 0 && (
                <Alert
                  type="info"
                  showIcon
                  style={{ marginBottom: 12 }}
                  title={`该连接器需要以下设置项：${requiredSettingKeys.join('、')}`}
                  description="按 key=value 每行一项填写；留空会导致启用后「测试」失败。"
                />
              )}
              <Form.Item
                name="settingText"
                label={t('connectors.provision.fieldSettings')}
                tooltip={t('connectors.provision.settingsTooltip')}
              >
                <Input.TextArea
                  rows={3}
                  placeholder={
                    requiredSettingKeys.length > 0
                      ? requiredSettingKeys.map((k) => `${k}=`).join('\n')
                      : t('connectors.provision.settingsPlaceholder')
                  }
                />
              </Form.Item></>}
            </Form>
          </>
        )}
      </Modal>

      <Modal
        title={sendTarget ? t('connectors.send.title', { name: sendTarget.name }) : t('connectors.actions.send')}
        open={sendOpen}
        onCancel={() => setSendOpen(false)}
        confirmLoading={submitBusy}
        onOk={submitSend}
        width={600}
        okText={t('connectors.actions.send')}
        cancelText={t('common.cancel')}
      >
        <Form form={sendForm} layout="vertical">
          <Form.Item name="channel" label={t('connectors.send.fieldChannel')} rules={[{ required: true }]}>
            <Input placeholder={t('connectors.send.channelPlaceholder')} />
          </Form.Item>
          <Form.Item name="type" label={t('connectors.send.fieldType')} rules={[{ required: true }]}>
            <Input placeholder={t('connectors.send.typePlaceholder')} />
          </Form.Item>
          <Form.Item name="title" label={t('connectors.send.fieldTitle')}>
            <Input placeholder={t('connectors.send.titlePlaceholder')} />
          </Form.Item>
          <Form.Item name="content" label={t('connectors.send.fieldContent')} rules={[{ required: true }]}>
            <Input.TextArea rows={4} />
          </Form.Item>
        </Form>
      </Modal>

      <Drawer
        title={detailTarget ? detailTarget.title : ''}
        open={detailOpen}
        onClose={() => setDetailOpen(false)}
        size={520}
      >
        {detailTarget && (
          <Space orientation="vertical" style={{ width: '100%' }} size="middle">
            <div>
              <Text type="secondary">{t('connectors.detail.identifier')}</Text>
              <div><Text code>{detailTarget.name}</Text> <Tag>v{detailTarget.version}</Tag></div>
            </div>
            <div>
              <Text type="secondary">{t('connectors.detail.providerType')}</Text>
              <div><Tag>{detailTarget.provider}</Tag><Tag color="blue">{detailTarget.type}</Tag></div>
            </div>
            <div>
              <Text type="secondary">{t('connectors.detail.description')}</Text>
              <Paragraph>{detailTarget.description}</Paragraph>
            </div>
            <div>
              <Text type="secondary">{t('connectors.detail.capabilities')}</Text>
              <div>{detailTarget.capabilities.map(c => <Tag key={c} color="geekblue">{c}</Tag>)}</div>
            </div>
            {detailTarget.tags && detailTarget.tags.length > 0 && (
              <div>
                <Text type="secondary">{t('connectors.detail.tags')}</Text>
                <div>{detailTarget.tags.map(t => <Tag key={t}>{t}</Tag>)}</div>
              </div>
            )}
            {detailTarget.homepage && (
              <div>
                <Text type="secondary">{t('connectors.detail.homepage')}</Text>
                <div><a href={detailTarget.homepage} target="_blank" rel="noreferrer">{detailTarget.homepage}</a></div>
              </div>
            )}
          </Space>
        )}
      </Drawer>
    </PageContainer>
  );
}
