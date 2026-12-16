'use client';

import { usePermissions } from '@/lib/hooks/use-permissions';
import { PERM } from '@/lib/permissions';
import { loadDirectory } from '@/lib/api/load-directory';

import {
  RefreshCw,
  Save,
  Mail,
  Network,
  Globe,
  Database,
  MemoryStick,
  Settings,
  Shield,
  Clock,
  Cpu,
} from 'lucide-react';

import React, { useState, useEffect } from 'react';
import {
  Card,
  Tabs,
  Form,
  Input,
  Select,
  Switch,
  Button,
  App,
  Space,
  Row,
  Col,
  Typography,
  Divider,
  InputNumber,
  Alert,
  Tooltip,
  Badge,
  Statistic,
  Tag,
  Modal,
  Progress,
} from 'antd';
const { Title, Text } = Typography;
const { TextArea } = Input;
const { Password } = Input;

// 引入系统配置API
import { SystemConfigAPI } from '@/lib/api/system-config-api';
import { formatUptime } from '@/lib/utils/metric-format';
import type { SystemStats } from '@/types/dashboard';

const BOOLEAN_CONFIG_KEYS = new Set([
  'passwordRequireUppercase',
  'passwordRequireLowercase',
  'passwordRequireNumbers',
  'passwordRequireSpecialChars',
  'enable2FA',
  'smtpEnableSSL',
]);

const NUMBER_CONFIG_KEYS = new Set([
  'sessionTimeout',
  'maxFileSize',
  'passwordMinLength',
  'loginMaxAttempts',
  'accountLockoutDuration',
  'smtpPort',
]);

const normalizeConfigValue = (key: string, value: unknown): unknown => {
  if (BOOLEAN_CONFIG_KEYS.has(key)) {
    if (typeof value === 'boolean') return value;
    if (typeof value === 'string') return value.toLowerCase() === 'true';
    return Boolean(value);
  }

  if (NUMBER_CONFIG_KEYS.has(key)) {
    if (typeof value === 'number') return value;
    const parsed = Number(value);
    return Number.isFinite(parsed) ? parsed : undefined;
  }

  return value;
};

const serializeConfigValue = (value: unknown): string => {
  if (value === null || value === undefined) return '';
  if (typeof value === 'string') return value;
  if (typeof value === 'boolean') return value ? 'true' : 'false';
  if (typeof value === 'number') return String(value);
  return JSON.stringify(value);
};

export default function SystemConfiguration() {
  const { message } = App.useApp();
  const { hasPermission } = usePermissions();
  const canWrite = hasPermission(PERM.system_config.write);
  const [loadState, setLoadState] = useState<'loading' | 'ready' | 'error'>('loading');
  const request = React.useRef(0);
  const [form] = Form.useForm();
  const [activeTab, setActiveTab] = useState('general');
  const [config, setConfig] = useState<Record<string, unknown>>({});
  const [hasChanges, setHasChanges] = useState(false);
  const [isSaving, setIsSaving] = useState(false);
  const [systemStats, setSystemStats] = useState<SystemStats | null>(null);
  const [initialConfig, setInitialConfig] = useState<Record<string, unknown>>({});

  const memoryMeasured = systemStats?.availability.memory === 'measured';

  // 加载系统配置
  const loadConfig = async () => {
    const seq = ++request.current;
    setLoadState('loading');
    try {
      const items = await loadDirectory((page, pageSize) =>
        SystemConfigAPI.getConfigs({ page, pageSize })
      );
      if (seq !== request.current) return;
      const configMap: Record<string, unknown> = {};

      items.forEach((item: { key: string; value: unknown }) => {
        configMap[item.key] = normalizeConfigValue(item.key, item.value);
      });

      configMap.smtpPassword = '';
      setLoadState('ready');
      setConfig(configMap);
      setInitialConfig(configMap);
      form.setFieldsValue(configMap);
    } catch (error) {
      if (seq === request.current) setLoadState('error');
    }
  };

  // 初始化加载配置
  useEffect(() => {
    loadConfig();

    // 运行指标与系统健康卡共用同一份后端 DTO；轮询不叠加在途请求，
    // 否则慢响应会覆盖新采样值。
    let inFlight = false;
    const fetchSystemStats = async () => {
      if (inFlight) return;
      inFlight = true;
      try {
        setSystemStats(await SystemConfigAPI.getSystemStatus());
      } catch (error) {
        console.error('Failed to fetch system status:', error);
        setSystemStats(null);
      } finally {
        inFlight = false;
      }
    };

    // 初始加载
    fetchSystemStats();

    // 定期更新
    const interval = setInterval(fetchSystemStats, 5000);
    return () => {
      request.current++;
      clearInterval(interval);
    };
  }, []);

  // 表单值变化时标记为有更改
  const handleFormChange = () => {
    setHasChanges(true);
  };

  // 重置表单
  const handleReset = () => {
    form.setFieldsValue(initialConfig);
    setHasChanges(false);
  };

  // 保存配置
  const handleSave = async () => {
    if (!canWrite || isSaving || loadState !== 'ready') return;
    setIsSaving(true);
    try {
      const values = form.getFieldsValue(true);
      const changed = Object.keys(values).filter(
        key => serializeConfigValue(values[key]) !== serializeConfigValue(initialConfig[key])
      );
      if (!changed.length) {
        setHasChanges(false);
        return;
      }
      await form.validateFields(changed);
      const updates = changed.map(key => ({ key, value: serializeConfigValue(values[key]) }));
      await SystemConfigAPI.updateConfigs(updates);
      const saved = { ...initialConfig, ...values, smtpPassword: '' };
      setInitialConfig(saved);
      form.setFieldValue('smtpPassword', '');
      message.success('配置保存成功');
      setHasChanges(false);
    } catch (error) {
      if (error && typeof error === 'object' && 'errorFields' in error) {
        message.warning('请检查已修改的配置项');
      } else {
        message.error('保存配置失败，已保留修改，请重试');
      }
    } finally {
      setIsSaving(false);
    }
  };

  // 通用设置表单项
  const GeneralSettings = () => (
    <div className='space-y-6'>
      <div>
        <Title level={5} className='!mb-4'>
          基础设置
        </Title>
        <Row gutter={[16, 16]}>
          <Col span={12}>
            <Form.Item
              label='系统名称'
              name='systemName'
              rules={[{ required: true, message: '请输入系统名称' }]}
            >
              <Input placeholder='请输入系统名称' />
            </Form.Item>
          </Col>
          <Col span={12}>
            <Form.Item
              label='系统URL'
              name='systemUrl'
              rules={[
                { required: true, message: '请输入系统URL' },
                { type: 'url', message: '请输入有效的URL' },
              ]}
            >
              <Input placeholder='https://example.com' />
            </Form.Item>
          </Col>
        </Row>

        <Row gutter={[16, 16]}>
          <Col span={12}>
            <Form.Item
              label='时区'
              name='timezone'
              rules={[{ required: true, message: '请选择时区' }]}
            >
              <Select
                placeholder='请选择时区'
                options={[
                  { value: 'Asia/Shanghai', label: '亚洲/上海' },
                  { value: 'Asia/Tokyo', label: '亚洲/东京' },
                  { value: 'Europe/London', label: '欧洲/伦敦' },
                  { value: 'America/New_York', label: '美洲/纽约' },
                ]}
              />
            </Form.Item>
          </Col>
          <Col span={12}>
            <Form.Item
              label='语言'
              name='language'
              rules={[{ required: true, message: '请选择语言' }]}
            >
              <Select
                placeholder='请选择语言'
                options={[
                  { value: 'zh-CN', label: '简体中文' },
                  { value: 'en-US', label: 'English' },
                  { value: 'ja-JP', label: '日本語' },
                ]}
              />
            </Form.Item>
          </Col>
        </Row>

        <Row gutter={[16, 16]}>
          <Col span={12}>
            <Form.Item
              label='日期格式'
              name='dateFormat'
              rules={[{ required: true, message: '请选择日期格式' }]}
            >
              <Select
                placeholder='请选择日期格式'
                options={[
                  { value: 'YYYY-MM-DD', label: 'YYYY-MM-DD' },
                  { value: 'DD/MM/YYYY', label: 'DD/MM/YYYY' },
                  { value: 'MM/DD/YYYY', label: 'MM/DD/YYYY' },
                ]}
              />
            </Form.Item>
          </Col>
          <Col span={12}>
            <Form.Item
              label='时间格式'
              name='timeFormat'
              rules={[{ required: true, message: '请选择时间格式' }]}
            >
              <Select
                placeholder='请选择时间格式'
                options={[
                  { value: '24h', label: '24小时制' },
                  { value: '12h', label: '12小时制' },
                ]}
              />
            </Form.Item>
          </Col>
        </Row>
      </div>

      <Divider />

      <div>
        <Title level={5} className='!mb-4'>
          会话设置
        </Title>
        <Row gutter={[16, 16]}>
          <Col span={12}>
            <Form.Item
              label='会话超时时间(分钟)'
              name='sessionTimeout'
              rules={[{ required: true, message: '请输入会话超时时间' }]}
            >
              <InputNumber min={1} max={1440} style={{ width: '100%' }} />
            </Form.Item>
          </Col>
          <Col span={12}>
            <Form.Item
              label='最大文件大小(MB)'
              name='maxFileSize'
              rules={[{ required: true, message: '请输入最大文件大小' }]}
            >
              <InputNumber min={1} max={1024} style={{ width: '100%' }} />
            </Form.Item>
          </Col>
        </Row>

        <Form.Item
          label='允许的文件类型'
          name='allowedFileTypes'
          rules={[{ required: true, message: '请输入允许的文件类型' }]}
        >
          <Input placeholder='.pdf,.doc,.docx,.xls,.xlsx,.jpg,.png,.gif' />
        </Form.Item>
      </div>
    </div>
  );

  // 安全设置表单项
  const SecuritySettings = () => (
    <div className='space-y-6'>
      <div>
        <Title level={5} className='!mb-4'>
          密码策略
        </Title>
        <Row gutter={[16, 16]}>
          <Col span={12}>
            <Form.Item
              label='密码最小长度'
              name='passwordMinLength'
              rules={[{ required: true, message: '请输入密码最小长度' }]}
            >
              <InputNumber min={6} max={32} style={{ width: '100%' }} />
            </Form.Item>
          </Col>
        </Row>

        <Row gutter={[16, 16]}>
          <Col span={12}>
            <Form.Item label='需要大写字母' name='passwordRequireUppercase' valuePropName='checked'>
              <Switch />
            </Form.Item>
          </Col>
          <Col span={12}>
            <Form.Item label='需要小写字母' name='passwordRequireLowercase' valuePropName='checked'>
              <Switch />
            </Form.Item>
          </Col>
        </Row>

        <Row gutter={[16, 16]}>
          <Col span={12}>
            <Form.Item label='需要数字' name='passwordRequireNumbers' valuePropName='checked'>
              <Switch />
            </Form.Item>
          </Col>
          <Col span={12}>
            <Form.Item
              label='需要特殊字符'
              name='passwordRequireSpecialChars'
              valuePropName='checked'
            >
              <Switch />
            </Form.Item>
          </Col>
        </Row>
      </div>

      <Divider />

      <div>
        <Title level={5} className='!mb-4'>
          账户安全
        </Title>
        <Row gutter={[16, 16]}>
          <Col span={12}>
            <Form.Item
              label='登录失败次数限制'
              name='loginMaxAttempts'
              rules={[{ required: true, message: '请输入登录失败次数限制' }]}
            >
              <InputNumber min={1} max={10} style={{ width: '100%' }} />
            </Form.Item>
          </Col>
          <Col span={12}>
            <Form.Item
              label='账户锁定时间(分钟)'
              name='accountLockoutDuration'
              rules={[{ required: true, message: '请输入账户锁定时间' }]}
            >
              <InputNumber min={1} max={1440} style={{ width: '100%' }} />
            </Form.Item>
          </Col>
        </Row>

        <Form.Item label='启用双因素认证' name='enable2FA' valuePropName='checked'>
          <Switch />
        </Form.Item>
      </div>
    </div>
  );

  // 邮件设置表单项
  const EmailSettings = () => (
    <div className='space-y-6'>
      <div>
        <Title level={5} className='!mb-4'>
          SMTP设置
        </Title>
        <Row gutter={[16, 16]}>
          <Col span={12}>
            <Form.Item
              label='SMTP服务器'
              name='smtpHost'
              rules={[{ required: true, message: '请输入SMTP服务器' }]}
            >
              <Input placeholder='smtp.example.com' />
            </Form.Item>
          </Col>
          <Col span={12}>
            <Form.Item
              label='SMTP端口'
              name='smtpPort'
              rules={[{ required: true, message: '请输入SMTP端口' }]}
            >
              <InputNumber min={1} max={65535} style={{ width: '100%' }} />
            </Form.Item>
          </Col>
        </Row>

        <Row gutter={[16, 16]}>
          <Col span={12}>
            <Form.Item
              label='SMTP用户名'
              name='smtpUsername'
              rules={[{ required: true, message: '请输入SMTP用户名' }]}
            >
              <Input placeholder='username@example.com' />
            </Form.Item>
          </Col>
          <Col span={12}>
            <Form.Item label='SMTP密码' name='smtpPassword'>
              <Password placeholder='留空保留原密码，填写后将替换' autoComplete='new-password' />
            </Form.Item>
          </Col>
        </Row>

        <Form.Item label='启用SSL/TLS' name='smtpEnableSSL' valuePropName='checked'>
          <Switch />
        </Form.Item>
      </div>

      <Divider />

      <div>
        <Title level={5} className='!mb-4'>
          邮件模板
        </Title>
        <Form.Item
          label='发件人邮箱'
          name='emailFrom'
          rules={[
            { required: true, message: '请输入发件人邮箱' },
            { type: 'email', message: '请输入有效的邮箱地址' },
          ]}
        >
          <Input placeholder='noreply@example.com' />
        </Form.Item>

        <Form.Item label='系统通知模板' name='systemNotificationTemplate'>
          <TextArea rows={4} placeholder='请输入系统通知邮件模板' />
        </Form.Item>
      </div>
    </div>
  );

  // 标签页配置
  const tabItems = [
    {
      key: 'general',
      label: '通用设置',
      children: GeneralSettings(),
      icon: <Settings className='w-4 h-4' />,
    },
    {
      key: 'security',
      label: '安全设置',
      children: SecuritySettings(),
      icon: <Shield className='w-4 h-4' />,
    },
    {
      key: 'email',
      label: '邮件设置',
      children: EmailSettings(),
      icon: <Mail className='w-4 h-4' />,
    },
  ];

  return (
    <div className='space-y-6'>
      <div>
        <Title level={2} className='!mb-2 !text-gray-900'>
          <Settings className='inline-block w-6 h-6 mr-2' />
          系统配置
        </Title>
        <Text type='secondary'>管理系统全局设置和集成配置</Text>
      </div>

      {/* 系统状态统计 */}
      <Row gutter={[16, 16]}>
        <Col xs={24} sm={12} xl={6}>
          <Card className='h-full rounded-lg shadow-sm border border-gray-200'>
            <Statistic
              title='系统运行时间'
              value={systemStats ? formatUptime(systemStats.uptime) : '—'}
              prefix={<Clock className='w-5 h-5' />}
              styles={{ content: { color: '#52c41a' } }}
            />
          </Card>
        </Col>
        <Col xs={24} sm={12} xl={6}>
          <Card className='h-full rounded-lg shadow-sm border border-gray-200'>
            <Statistic
              title='Goroutine 数'
              value={systemStats?.goroutines ?? 0}
              prefix={<Network className='w-5 h-5' />}
              styles={{ content: { color: '#1890ff' } }}
            />
          </Card>
        </Col>
        <Col xs={24} sm={12} xl={6}>
          <Card className='h-full rounded-lg shadow-sm border border-gray-200'>
            <Statistic
              title='CPU 核心数'
              value={systemStats?.cores ?? 0}
              prefix={<Cpu className='w-5 h-5' />}
              styles={{ content: { color: '#fa8c16' } }}
            />
          </Card>
        </Col>
        <Col xs={24} sm={12} xl={6}>
          <Card className='h-full rounded-lg shadow-sm border border-gray-200'>
            <div className='flex items-center justify-between'>
              <div>
                <div className='text-sm text-gray-500'>内存使用率</div>
                <div className='text-2xl font-bold text-purple-600'>
                  {memoryMeasured ? `${Math.round(systemStats?.memoryUsage ?? 0)}%` : '未接入'}
                </div>
              </div>
              <MemoryStick className='w-8 h-8 text-purple-600' />
            </div>
            {memoryMeasured ? (
              <Progress
                percent={Math.round(systemStats?.memoryUsage ?? 0)}
                size='small'
                strokeColor='#722ed1'
              />
            ) : (
              <Text type='secondary' className='text-xs'>
                当前运行环境测不到内存上限（容器无 cgroup 限制且主机非 Linux）
              </Text>
            )}
          </Card>
        </Col>
      </Row>

      {/* 操作提示 */}
      {hasChanges && <Alert title='配置已修改，请及时保存' type='warning' showIcon closable />}

      {/* 配置表单 */}
      <Card className='rounded-lg shadow-sm border border-gray-200'>
        {loadState === 'error' && (
          <Alert
            type='error'
            title='加载系统配置失败'
            action={<Button onClick={loadConfig}>重试</Button>}
          />
        )}
        {!canWrite && <Alert type='info' title='当前账号仅可查看系统配置' />}
        <Form
          disabled={!canWrite || loadState !== 'ready' || isSaving}
          form={form}
          layout='vertical'
          initialValues={config}
          onValuesChange={handleFormChange}
        >
          <div className='mb-4 flex justify-between items-center'>
            <Title level={4}>配置管理</Title>
            <Space>
              <Button icon={<RefreshCw className='w-4 h-4' />} onClick={handleReset}>
                重置
              </Button>
              <Button
                type='primary'
                icon={<Save className='w-4 h-4' />}
                disabled={!canWrite || !hasChanges || loadState !== 'ready'}
                loading={isSaving}
                onClick={handleSave}
              >
                {isSaving ? '保存中...' : '保存配置'}
              </Button>
            </Space>
          </div>

          <Tabs items={tabItems} type='card' className='custom-tabs' />
        </Form>
      </Card>
    </div>
  );
}
