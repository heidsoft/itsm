'use client';

import React, { useEffect, useState } from 'react';
import {
  App,
  Alert,
  Badge,
  Button,
  Card,
  DatePicker,
  Form,
  Input,
  Modal,
  Popconfirm,
  Select,
  Space,
  Table,
  Tag,
  TimePicker,
  Typography,
} from 'antd';
import {
  PlusOutlined,
  ReloadOutlined,
  ClockCircleOutlined,
  EditOutlined,
  DeleteOutlined,
} from '@ant-design/icons';
import dayjs from 'dayjs';
import {
  emailIntakeService,
  type OnCallAcknowledgement,
  type OnCallAckStatus,
  type OnCallSchedule,
  type OnCallShift,
} from '@/lib/services/emailIntakeService';
import { GroupAPI } from '@/lib/api/group-api';
import { UserApi } from '@/lib/api/user-api';
import { BACKEND_MAX_PAGE_SIZE } from '@/lib/api/pagination';

const { Title, Text } = Typography;

interface Group {
  id: number;
  name: string;
}
interface User {
  id: number;
  name: string;
  email?: string;
}

// 回执状态文案与配色。四态闭集与后端唯一事实源一致
// （itsm-backend/handlers/on_call/acknowledgement.go）。
const ACK_STATUS_LABEL: Record<OnCallAckStatus, string> = {
  pending: '待确认',
  acknowledged: '已确认',
  declined: '已拒绝',
  escalated: '已升级',
};

const ACK_STATUS_COLOR: Record<OnCallAckStatus, string> = {
  pending: 'gold',
  acknowledged: 'green',
  declined: 'red',
  escalated: 'volcano',
};

export default function OnCallPage() {
  const { message } = App.useApp();
  const [schedules, setSchedules] = useState<OnCallSchedule[]>([]);
  const [shifts, setShifts] = useState<OnCallShift[]>([]);
  const [groups, setGroups] = useState<Group[]>([]);
  const [users, setUsers] = useState<User[]>([]);
  const [currentOnCall, setCurrentOnCall] = useState<
    Record<number, { userId: number; startAt: string; endAt: string } | null>
  >({});
  // 列表初值必须为 true：mount 必定发起首次拉取，初值 false 会让首帧先渲染空表格。
  const [listLoading, setListLoading] = useState(true);
  const [scheduleModal, setScheduleModal] = useState(false);
  const [shiftModal, setShiftModal] = useState(false);
  const [editShiftModal, setEditShiftModal] = useState(false);
  const [selectedSchedule, setSelectedSchedule] = useState<OnCallSchedule | null>(null);
  const [editingShift, setEditingShift] = useState<OnCallShift | null>(null);
  // 提交中标记：Modal 的 onOk 不会自动 loading（那是 Modal.confirm 才有的行为），
  // 没有标记时连点两次会创建两条排班/班次。
  const [submitBusy, setSubmitBusy] = useState(false);
  const [scheduleForm] = Form.useForm();
  const [shiftForm] = Form.useForm();
  const [editShiftForm] = Form.useForm();

  // ─── 值班确认回执（QA-0303）────────────────────────────────────
  const [acknowledgements, setAcknowledgements] = useState<OnCallAcknowledgement[]>([]);
  const [ackLoading, setAckLoading] = useState(true);
  // 回执加载失败必须显式标记，不能把"请求失败"渲染成"没有待确认回执"的假绿。
  const [ackError, setAckError] = useState<string | null>(null);
  const [ackSubmitBusy, setAckSubmitBusy] = useState(false);
  const [declineTarget, setDeclineTarget] = useState<OnCallAcknowledgement | null>(null);
  const [declineForm] = Form.useForm();

  const loadAcknowledgements = async () => {
    setAckLoading(true);
    setAckError(null);
    try {
      const res = await emailIntakeService.acknowledgements();
      setAcknowledgements(res.items || []);
    } catch (e) {
      setAcknowledgements([]);
      setAckError(e instanceof Error ? e.message : '加载值班确认回执失败');
    } finally {
      setAckLoading(false);
    }
  };
  useEffect(() => {
    loadAcknowledgements();
  }, []);

  const ackAction = async (
    ack: OnCallAcknowledgement,
    action: 'ack' | 'decline',
    reason?: string
  ) => {
    if (ackSubmitBusy) return;
    setAckSubmitBusy(true);
    try {
      if (action === 'ack') {
        await emailIntakeService.acknowledgeAcknowledgement(ack.id, ack.version);
        message.success('已确认受理');
      } else {
        await emailIntakeService.declineAcknowledgement(ack.id, ack.version, reason || '');
        message.success('已拒绝');
      }
      await loadAcknowledgements();
    } catch (e) {
      message.error(e instanceof Error ? e.message : '操作失败');
      // 失败后必须重新拉取：后端可能已改状态（版本冲突 / 终态），
      // 本地留着旧 version 会让下一次操作继续用过期版本。
      await loadAcknowledgements();
    } finally {
      setAckSubmitBusy(false);
    }
  };

  const submitDecline = async () => {
    if (!declineTarget) return;
    // validateFields 在校验不通过时会 reject：必须 catch，否则会产生
    // unhandled rejection（弹窗还开着，但控制台报错、且后续逻辑不执行）。
    let values: { reason: string };
    try {
      values = await declineForm.validateFields();
    } catch {
      // 校验失败：AntD 已在字段下方渲染提示，这里只需保持弹窗打开。
      return;
    }
    await ackAction(declineTarget, 'decline', values.reason);
    setDeclineTarget(null);
    declineForm.resetFields();
  };

  const load = async () => {
    setListLoading(true);
    try {
      const [s, g, u, sh] = await Promise.all([
        emailIntakeService.schedules(),
        GroupAPI.getGroups({ pageSize: 100 }),
        UserApi.getUsers({ pageSize: BACKEND_MAX_PAGE_SIZE }),
        emailIntakeService.shifts(),
      ]);
      setSchedules(s.items);
      setGroups((g.items || []).map((gr) => ({ id: gr.id, name: gr.name })));
      setUsers((u.items || []).map((usr) => ({ id: usr.id, name: usr.name || usr.username, email: usr.email })));
      setShifts(sh.items || []);

      // Load current on-call for each schedule
      const onCallMap: Record<number, { userId: number; startAt: string; endAt: string } | null> =
        {};
      for (const sch of s.items) {
        try {
          const res = await emailIntakeService.currentOnCall(sch.groupId);
          if (res) onCallMap[sch.groupId] = res;
        } catch {
          /* no active shift */
        }
      }
      setCurrentOnCall(onCallMap);
    } catch {
      message.error('加载失败');
    } finally {
      setListLoading(false);
    }
  };
  useEffect(() => {
    load();
  }, []);

  const saveSchedule = async () => {
    if (submitBusy) return;
    setSubmitBusy(true);
    try {
      // validateFields 必须在 try 内：校验不通过会 reject，若留在 try 外则
      // finally 不执行，submitBusy 永久为 true，按钮从此无法再点。
      const v = await scheduleForm.validateFields();
      await emailIntakeService.createSchedule({
        ...v,
        timezone: v.timezone || 'Asia/Shanghai',
        status: 'active',
      });
      message.success('排班已创建');
      setScheduleModal(false);
      scheduleForm.resetFields();
      load();
    } catch {
      message.error('保存失败');
    } finally {
      setSubmitBusy(false);
    }
  };

  const saveShift = async () => {
    if (submitBusy) return;
    setSubmitBusy(true);
    try {
      const v = await shiftForm.validateFields();
      const startAt = v.range[0].toISOString();
      const endAt = v.range[1].toISOString();
      await emailIntakeService.createShift({
        scheduleId: selectedSchedule!.id,
        userId: v.userId,
        startAt,
        endAt,
      });
      message.success('班次已添加');
      setShiftModal(false);
      shiftForm.resetFields();
      load();
    } catch {
      message.error('保存失败');
    } finally {
      setSubmitBusy(false);
    }
  };

  const updateShift = async () => {
    if (submitBusy) return;
    setSubmitBusy(true);
    try {
      const v = await editShiftForm.validateFields();
      const startAt = v.range[0].toISOString();
      const endAt = v.range[1].toISOString();
      await emailIntakeService.updateShift(editingShift!.id, {
        scheduleId: editingShift!.scheduleId,
        userId: v.userId,
        startAt,
        endAt,
      });
      message.success('班次已更新');
      setEditShiftModal(false);
      editShiftForm.resetFields();
      setEditingShift(null);
      load();
    } catch {
      message.error('更新失败');
    } finally {
      setSubmitBusy(false);
    }
  };

  const removeShift = async (id: number) => {
    try {
      await emailIntakeService.deleteShift(id);
      message.success('班次已删除');
      load();
    } catch {
      message.error('删除失败');
    }
  };

  const openEditShift = (shift: OnCallShift) => {
    setEditingShift(shift);
    editShiftForm.setFieldsValue({
      userId: shift.userId,
      range: [dayjs(shift.startAt), dayjs(shift.endAt)],
    });
    setEditShiftModal(true);
  };

  const userName = (id: number) =>
    users.find(u => u.id === id)?.name || users.find(u => u.id === id)?.email || `用户#${id}`;
  const groupName = (id: number) => groups.find(g => g.id === id)?.name || `组#${id}`;

  const scheduleColumns = [
    { title: 'ID', dataIndex: 'id', width: 60 },
    { title: '排班名称', dataIndex: 'name' },
    { title: '支持组', render: (_: unknown, r: OnCallSchedule) => groupName(r.groupId) },
    { title: '时区', dataIndex: 'timezone' },
    {
      title: '当前值班人',
      render: (_: unknown, r: OnCallSchedule) => {
        const oc = currentOnCall[r.groupId];
        return oc ? (
          <Space orientation='vertical' size={0}>
            <Badge status='processing' text={<Text strong>{userName(oc.userId)}</Text>} />
            <Text type='secondary' style={{ fontSize: 12 }}>
              <ClockCircleOutlined /> {dayjs(oc.startAt).format('MM-DD HH:mm')} ~{' '}
              {dayjs(oc.endAt).format('MM-DD HH:mm')}
            </Text>
          </Space>
        ) : (
          <Tag color='default'>无人值班</Tag>
        );
      },
    },
    {
      title: '状态',
      dataIndex: 'status',
      render: (s: string) => (
        <Tag color={s === 'active' ? 'green' : 'default'}>{s === 'active' ? '活跃' : s}</Tag>
      ),
    },
    {
      title: '操作',
      width: 120,
      render: (_: unknown, r: OnCallSchedule) => (
        <Button
          size='small'
          icon={<PlusOutlined />}
          onClick={() => {
            setSelectedSchedule(r);
            setShiftModal(true);
          }}
        >
          安排班次
        </Button>
      ),
    },
  ];

  const shiftColumns = [
    { title: 'ID', dataIndex: 'id', width: 60 },
    {
      title: '排班',
      render: (_: unknown, r: OnCallShift) => {
        const sch = schedules.find(s => s.id === r.scheduleId);
        return sch ? sch.name : `排班#${r.scheduleId}`;
      },
    },
    {
      title: '值班工程师',
      render: (_: unknown, r: OnCallShift) => userName(r.userId),
    },
    {
      title: '开始时间',
      render: (_: unknown, r: OnCallShift) => dayjs(r.startAt).format('YYYY-MM-DD HH:mm'),
    },
    {
      title: '结束时间',
      render: (_: unknown, r: OnCallShift) => dayjs(r.endAt).format('YYYY-MM-DD HH:mm'),
    },
    {
      title: '操作',
      width: 120,
      render: (_: unknown, r: OnCallShift) => (
        <Space size='small'>
          <Button size='small' aria-label='编辑班次' icon={<EditOutlined />} onClick={() => openEditShift(r)} />
          <Popconfirm title='确定删除此班次？' onConfirm={() => removeShift(r.id)}>
            <Button size='small' aria-label='删除班次' danger icon={<DeleteOutlined />} />
          </Popconfirm>
        </Space>
      ),
    },
  ];

  // ─── 值班确认回执列（QA-0303）──────────────────────────────────
  // 终态（acknowledged / declined / escalated）不再给操作按钮——后端也会拒，
  // 前端隐藏只是避免用户点出必然失败的请求。
  const ackColumns = [
    {
      title: '派单目标',
      render: (_: unknown, r: OnCallAcknowledgement) => (
        <span>
          {r.targetType} #{r.targetId}
        </span>
      ),
    },
    {
      title: '值班人',
      render: (_: unknown, r: OnCallAcknowledgement) => userName(r.assigneeId),
    },
    {
      title: '状态',
      render: (_: unknown, r: OnCallAcknowledgement) => (
        <Tag color={ACK_STATUS_COLOR[r.status] || 'default'}>
          {ACK_STATUS_LABEL[r.status] || r.status}
        </Tag>
      ),
    },
    {
      title: '派单时间',
      render: (_: unknown, r: OnCallAcknowledgement) =>
        dayjs(r.createdAt).format('YYYY-MM-DD HH:mm'),
    },
    {
      title: '处理时间',
      render: (_: unknown, r: OnCallAcknowledgement) =>
        r.decidedAt ? dayjs(r.decidedAt).format('YYYY-MM-DD HH:mm') : '-',
    },
    {
      title: '原因',
      render: (_: unknown, r: OnCallAcknowledgement) => r.reason || '-',
    },
    {
      title: '操作',
      width: 160,
      render: (_: unknown, r: OnCallAcknowledgement) =>
        r.status === 'pending' ? (
          <Space size='small'>
            <Button
              size='small'
              type='primary'
              loading={ackSubmitBusy}
              onClick={() => ackAction(r, 'ack')}
            >
              确认受理
            </Button>
            <Button
              size='small'
              danger
              disabled={ackSubmitBusy}
              onClick={() => {
                declineForm.resetFields();
                setDeclineTarget(r);
              }}
            >
              拒绝
            </Button>
          </Space>
        ) : (
          <Text type='secondary'>已处理</Text>
        ),
    },
  ];

  return (
    <div>
      <Card className='mb-4'>
        <div className='flex items-center justify-between mb-4'>
          <Title level={4} className='!mb-0'>
            值班排班管理
          </Title>
          <Space>
            <Button icon={<ReloadOutlined />} onClick={load}>
              刷新
            </Button>
            <Button
              type='primary'
              icon={<PlusOutlined />}
              onClick={() => {
                scheduleForm.resetFields();
                setScheduleModal(true);
              }}
            >
              新建排班
            </Button>
          </Space>
        </div>
        <Table
          rowKey='id'
          loading={listLoading}
          columns={scheduleColumns}
          dataSource={schedules}
          pagination={false}
        />
      </Card>

      <Card className='mb-4'>
        <div className='flex items-center justify-between mb-4'>
          <Title level={4} className='!mb-0'>
            值班确认回执
          </Title>
          <Button icon={<ReloadOutlined />} onClick={loadAcknowledgements}>
            刷新
          </Button>
        </div>
        {ackError ? (
          <Alert
            type='error'
            showIcon
            title='值班确认回执加载失败'
            description={ackError}
            className='mb-4'
          />
        ) : null}
        <Table
          rowKey='id'
          loading={ackLoading}
          columns={ackColumns}
          dataSource={acknowledgements}
          pagination={{ pageSize: 10 }}
        />
      </Card>

      <Card>
        <div className='flex items-center justify-between mb-4'>
          <Title level={4} className='!mb-0'>
            班次列表
          </Title>
        </div>
        <Table
          rowKey='id'
          loading={listLoading}
          columns={shiftColumns}
          dataSource={shifts}
          pagination={{ pageSize: 10 }}
        />
      </Card>

      <Modal
        title='新建排班'
        open={scheduleModal}
        onOk={saveSchedule}
        confirmLoading={submitBusy}
        onCancel={() => setScheduleModal(false)}
      >
        <Form form={scheduleForm} layout='vertical'>
          <Form.Item name='name' label='排班名称' rules={[{ required: true }]}>
            <Input placeholder='请输入排班名称（例如：NOC 7×24 排班）' />
          </Form.Item>
          <Form.Item name='groupId' label='支持组' rules={[{ required: true }]}>
            <Select
              placeholder={groups.length === 0 ? '暂无可选支持组' : '选择支持组'}
              showSearch
              optionFilterProp='label'
              notFoundContent={groups.length === 0 ? '当前租户尚无支持组，请先在「支持组」菜单创建' : '无匹配项'}
              options={groups.map(g => ({ value: g.id, label: g.name }))}
            />
          </Form.Item>
          <Form.Item name='timezone' label='时区' initialValue='Asia/Shanghai'>
            <Select
              options={[
                { value: 'Asia/Shanghai', label: 'Asia/Shanghai (UTC+8)' },
                { value: 'Asia/Tokyo', label: 'Asia/Tokyo (UTC+9)' },
                { value: 'UTC', label: 'UTC' },
              ]}
            />
          </Form.Item>
        </Form>
      </Modal>

      <Modal
        title={`安排班次 - ${selectedSchedule?.name || ''}`}
        open={shiftModal}
        onOk={saveShift}
        confirmLoading={submitBusy}
        onCancel={() => setShiftModal(false)}
      >
        <Form form={shiftForm} layout='vertical'>
          <Form.Item name='userId' label='值班工程师' rules={[{ required: true }]}>
            <Select
              placeholder='选择工程师'
              showSearch
              optionFilterProp='label'
              options={users.map(u => ({
                value: u.id,
                label: u.name || u.email || `用户#${u.id}`,
              }))}
            />
          </Form.Item>
          <Form.Item name='range' label='值班时段' rules={[{ required: true }]}>
            <DatePicker.RangePicker showTime className='w-full' format='YYYY-MM-DD HH:mm' />
          </Form.Item>
        </Form>
      </Modal>

      <Modal
        title='编辑班次'
        open={editShiftModal}
        onOk={updateShift}
        confirmLoading={submitBusy}
        onCancel={() => {
          setEditShiftModal(false);
          editShiftForm.resetFields();
          setEditingShift(null);
        }}
      >
        <Form form={editShiftForm} layout='vertical'>
          <Form.Item name='userId' label='值班工程师' rules={[{ required: true }]}>
            <Select
              placeholder='选择工程师'
              showSearch
              optionFilterProp='label'
              options={users.map(u => ({
                value: u.id,
                label: u.name || u.email || `用户#${u.id}`,
              }))}
            />
          </Form.Item>
          <Form.Item name='range' label='值班时段' rules={[{ required: true }]}>
            <DatePicker.RangePicker showTime className='w-full' format='YYYY-MM-DD HH:mm' />
          </Form.Item>
        </Form>
      </Modal>

      <Modal
        title='拒绝值班回执'
        open={declineTarget !== null}
        onOk={submitDecline}
        confirmLoading={ackSubmitBusy}
        onCancel={() => {
          setDeclineTarget(null);
          declineForm.resetFields();
        }}
      >
        <Form form={declineForm} layout='vertical'>
          <Form.Item
            name='reason'
            label='拒绝原因'
            rules={[{ required: true, message: '拒绝必须填写原因' }]}
          >
            <Input.TextArea
              rows={3}
              placeholder='请说明拒绝原因（例如：不在值班时段 / 设备不可用）'
            />
          </Form.Item>
        </Form>
      </Modal>
    </div>
  );
}
