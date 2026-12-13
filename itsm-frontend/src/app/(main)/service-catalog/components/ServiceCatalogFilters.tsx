'use client';

import React from 'react';
import { Card, Row, Col, Input, Select, Button, Tooltip } from 'antd';
import { RefreshCw, PlusCircle } from 'lucide-react';
import { useI18n } from '@/lib/i18n';
import type { CIType, CloudService } from '@/types/biz/cmdb';

const { Search: SearchInput } = Input;

interface ServiceCatalogFiltersProps {
  onSearch: (value: string) => void;
  searchText?: string;
  ciTypeFilter?: number;
  cloudServiceFilter?: number;
  refreshing?: boolean;
  onReset?: () => void;
  onCITypeFilterChange: (value: number) => void;
  onCloudServiceFilterChange: (value: number) => void;
  ciTypes: CIType[];
  cloudServices: CloudService[];
  showCMDBFilters?: boolean;
  optionsLoading?: boolean;
  onCreateService?: () => void;
  onRefresh: () => void;
}

export const ServiceCatalogFilters: React.FC<ServiceCatalogFiltersProps> = ({
  onSearch,
  searchText, ciTypeFilter, cloudServiceFilter, refreshing, onReset,
  onCITypeFilterChange,
  onCloudServiceFilterChange,
  ciTypes,
  cloudServices,
  showCMDBFilters = true,
  optionsLoading,
  onCreateService,
  onRefresh,
}) => {
  const { t } = useI18n();
  return (
    <Card style={{ marginBottom: 24 }}>
      <Row gutter={[12, 12]} align="middle">
        <Col xs={24} sm={12} md={6}>
          <SearchInput
            placeholder={t('serviceCatalog.searchPlaceholder')}
            allowClear
            value={searchText}
            onChange={event => onSearch(event.target.value)}
            onSearch={onSearch}
            size="large"
            enterButton
            aria-label="搜索服务目录"
          />
        </Col>
        {showCMDBFilters && (
          <>
            <Col xs={24} sm={12} md={5}>
              <Select
                placeholder="配置项类型"
                aria-label="配置项类型"
                value={ciTypeFilter}
                showSearch={{ optionFilterProp: 'label' }}
                size="large"
                allowClear
                loading={optionsLoading}
                onChange={onCITypeFilterChange}
                style={{ width: '100%' }}
                options={ciTypes.map(type => ({ value: type.id, label: type.name }))}
              />
            </Col>
            <Col xs={24} sm={12} md={5}>
              <Select
                placeholder="云服务"
                size="large"
                allowClear
                loading={optionsLoading}
                value={cloudServiceFilter}
                aria-label="云服务"
                showSearch={{ optionFilterProp: 'label' }}
                onChange={onCloudServiceFilterChange}
                style={{ width: '100%' }}
                options={cloudServices.map(service => ({
                  value: service.id,
                  label: `${service.serviceName} (${service.resourceTypeName})`,
                }))}
              />
            </Col>
          </>
        )}
        <Col flex="auto">
          <div className="flex flex-wrap items-center gap-2">
            <Tooltip title="重新加载服务目录">
              <Button icon={<RefreshCw size={16} />} onClick={onRefresh} loading={refreshing}
                aria-label="刷新服务目录" size="large">{t('serviceCatalog.refresh')}</Button>
            </Tooltip>
            {onReset && <Button size="large" onClick={onReset}>清空条件</Button>}
            {onCreateService && (
              <Button type="primary" icon={<PlusCircle size={16} />} size="large" onClick={onCreateService}>
                {t('serviceCatalog.newService')}
              </Button>
            )}
          </div>
        </Col>
      </Row>
    </Card>
  );
};
