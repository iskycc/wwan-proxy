import { memo, useEffect, useState } from 'react';
import {
  Alert,
  Button,
  Card,
  Col,
  Grid,
  Row,
  Segmented,
  Select,
  Space,
  Table,
  Tabs,
  Typography,
} from 'antd';
import type { TableColumnsType } from 'antd';
import { ReloadOutlined } from '@ant-design/icons';
import MetricCard from '../components/MetricCard';
import { useQuery } from '../hooks/useQuery';
import { bytes } from '../lib/format';
import type { ServerConfig, TrafficRank, TrafficRanking } from '../types';

type Group = 'source' | 'destination';
const groups: { key: Group; label: string }[] = [
  { key: 'source', label: '来源 IP' },
  { key: 'destination', label: '目标网站' },
];

const Ranking = memo(function Ranking({ path, label }: { path: string; label: string }) {
  const result = useQuery<TrafficRanking>(path);
  const { loading, refresh } = result;
  useEffect(() => {
    if (loading) return;
    const timer = setTimeout(refresh, 15000);
    return () => clearTimeout(timer);
  }, [loading, refresh]);
  const compact = !Grid.useBreakpoint().sm;
  const total = result.data?.total;
  const columns: TableColumnsType<TrafficRank> = [
    {
      title: label,
      dataIndex: 'label',
      width: compact ? '52%' : '46%',
      render: (value: string) => (
        <Typography.Text className="traffic-rank-label">{value || '其他'}</Typography.Text>
      ),
    },
    {
      title: '总流量',
      align: 'right',
      render: (_, row) => (
        <>
          <Typography.Text strong className="traffic-rank-volume">
            {bytes(row.upload_bytes + row.download_bytes)}
          </Typography.Text>
          {compact && (
            <>
              <Typography.Text type="secondary" className="traffic-rank-volume">
                上传 {bytes(row.upload_bytes)}
              </Typography.Text>
              <Typography.Text type="secondary" className="traffic-rank-volume">
                下载 {bytes(row.download_bytes)}
              </Typography.Text>
            </>
          )}
        </>
      ),
    },
    {
      title: '上传',
      align: 'right',
      dataIndex: 'upload_bytes',
      responsive: ['sm'],
      render: bytes,
    },
    {
      title: '下载',
      align: 'right',
      dataIndex: 'download_bytes',
      responsive: ['sm'],
      render: bytes,
    },
  ];

  return (
    <Space orientation="vertical" size={16} className="full-width">
      {result.error && (
        <Alert
          type="error"
          title={result.error}
          showIcon
          action={<Button onClick={result.refresh}>重试</Button>}
        />
      )}
      <Row gutter={[16, 16]}>
        <Col xs={24} sm={8}>
          <MetricCard
            title="总流量"
            value={total ? bytes(total.upload_bytes + total.download_bytes) : '—'}
          />
        </Col>
        <Col xs={12} sm={8}>
          <MetricCard title="上传流量" value={total ? bytes(total.upload_bytes) : '—'} />
        </Col>
        <Col xs={12} sm={8}>
          <MetricCard title="下载流量" value={total ? bytes(total.download_bytes) : '—'} />
        </Col>
      </Row>
      <Card className="records-card">
        {result.data && result.data.entries > 50 && (
          <Typography.Text type="secondary" className="traffic-rank-metadata">
            按总流量展示前 50 项
          </Typography.Text>
        )}
        {result.data?.other && (
          <Typography.Text type="secondary" className="traffic-rank-metadata">
            总计包含未识别或超过明细上限的流量。
          </Typography.Text>
        )}
        <Table<TrafficRank>
          rowKey="label"
          tableLayout="fixed"
          size="small"
          columns={columns}
          dataSource={result.data?.rows}
          loading={result.loading && !result.data}
          pagination={{
            pageSize: 10,
            hideOnSinglePage: true,
            showSizeChanger: false,
            size: 'small',
          }}
          locale={{ emptyText: result.error ? '读取流量统计失败' : '所选时段暂无流量记录' }}
        />
      </Card>
    </Space>
  );
});

export default function TrafficPage({ servers }: { servers?: ServerConfig[] }) {
  const [server, setServer] = useState(0);
  const [range, setRange] = useState('24h');
  const [group, setGroup] = useState<Group>('source');
  const [revision, setRevision] = useState(0);
  const exits = useQuery<Pick<ServerConfig, 'id' | 'name'>[]>(
    servers ? null : '/api/stats/servers',
  );
  const query = new URLSearchParams({ group, range });
  if (server) query.set('server_id', String(server));
  const path = '/api/traffic?' + query;

  return (
    <Space orientation="vertical" size={16} className="full-width">
      <Card>
        {exits.error && !servers && (
          <Alert className="form-alert" type="error" showIcon title={exits.error} />
        )}
        <div className="statistics-toolbar">
          <Select
            aria-label="流量统计出口"
            className="statistics-select"
            value={server}
            onChange={setServer}
            options={[
              { value: 0, label: '全部出口' },
              ...(servers ?? exits.data ?? []).map(({ id, name }) => ({ value: id!, label: name })),
            ]}
          />
          <Segmented
            aria-label="统计时段"
            value={range}
            onChange={setRange}
            options={[
              { value: 'hour', label: '本小时' },
              { value: '24h', label: '24 小时' },
              { value: '7d', label: '7 天' },
            ]}
          />
          <Button
            icon={<ReloadOutlined />}
            onClick={() => {
              setRevision((value) => value + 1);
              if (!servers) exits.refresh();
            }}
          >
            刷新流量
          </Button>
        </div>
      </Card>
      <Tabs
        activeKey={group}
        onChange={(key) => setGroup(key === 'destination' ? 'destination' : 'source')}
        items={groups.map((item) => ({
          ...item,
          children: item.key === group && (
            <Ranking key={path + '#' + revision} path={path} label={item.label} />
          ),
        }))}
      />
    </Space>
  );
}
