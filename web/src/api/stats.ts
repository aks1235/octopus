import { queryOptions, useQuery } from '@tanstack/react-query';
import { apiRequest } from './client';
import { statsDailyQueryOptions, statsHourlyQueryOptions, statsRankDailyQueryOptions, statsTotalQueryOptions, todayDateStr } from './queries';
import { formatCount, formatMoney, formatRate, formatTime } from '@/lib/utils';

/**
 * 统计数据
 */
export interface StatsMetrics {
    input_token: number;
    // 缓存命中/写入是 input_token 的拆分项, 不是额外增量; 老数据或上游未返回时为 0。
    cache_read_token?: number;
    cache_write_token?: number;
    output_token: number;
    input_cost: number;
    output_cost: number;
    wait_time: number;
    // 延时只统计成功样本: 总耗时与流式首字各记一份累计值和样本数, 老响应缺省按 0 处理。
    duration_sum?: number;
    duration_count?: number;
    // 输出速度单独成对累计: 只含成功且有输出词元的请求, 与历史全量 output_token / duration_sum 解耦。
    speed_duration_sum?: number;
    speed_output_token?: number;
    ftut_sum?: number;
    ftut_count?: number;
    request_success: number;
    request_failed: number;
}

export interface StatsMetricsFormatted {
    input_token: ReturnType<typeof formatCount>;
    cache_read_token: ReturnType<typeof formatCount>;
    cache_write_token: ReturnType<typeof formatCount>;
    // 新增输入 = 输入 - 缓存命中 - 缓存写入, 仅用于展示构成; 合计仍走 input_token, 不重复计算。
    new_input_token: ReturnType<typeof formatCount>;
    output_token: ReturnType<typeof formatCount>;
    input_cost: ReturnType<typeof formatMoney>;
    output_cost: ReturnType<typeof formatMoney>;
    wait_time: ReturnType<typeof formatTime>;
    avg_duration: ReturnType<typeof formatTime>;
    avg_first_token: ReturnType<typeof formatTime>;
    output_speed: ReturnType<typeof formatRate>;
    speed_duration_sum: ReturnType<typeof formatCount>;
    speed_output_token: ReturnType<typeof formatCount>;
    duration_samples: number;
    first_token_samples: number;
    request_success: ReturnType<typeof formatCount>;
    request_failed: ReturnType<typeof formatCount>;

    request_count: ReturnType<typeof formatCount>;
    total_token: ReturnType<typeof formatCount>;
    total_cost: ReturnType<typeof formatMoney>;
}

// formatStatsMetrics 把一组累计统计格式化为界面展示字段，并补齐合计项。
// 渠道、渠道模型和渠道凭据各自维护独立计数，均按同一口径展示。
export function formatStatsMetrics(metrics: StatsMetrics): StatsMetricsFormatted {
    // 老备份与老版本响应没有缓存两列, 缺省按 0 处理: 此时新增输入等于全部输入, 与升级前口径一致。
    const cacheRead = metrics.cache_read_token ?? 0;
    const cacheWrite = metrics.cache_write_token ?? 0;
    const durationSum = metrics.duration_sum ?? 0;
    const durationCount = metrics.duration_count ?? 0;
    const speedDurationSum = metrics.speed_duration_sum ?? 0;
    const speedOutputToken = metrics.speed_output_token ?? 0;
    const ftutSum = metrics.ftut_sum ?? 0;
    const ftutCount = metrics.ftut_count ?? 0;
    return {
        input_token: formatCount(metrics.input_token),
        cache_read_token: formatCount(cacheRead),
        cache_write_token: formatCount(cacheWrite),
        new_input_token: formatCount(Math.max(0, metrics.input_token - cacheRead - cacheWrite)),
        output_token: formatCount(metrics.output_token),
        total_token: formatCount(metrics.input_token + metrics.output_token),
        input_cost: formatMoney(metrics.input_cost),
        output_cost: formatMoney(metrics.output_cost),
        total_cost: formatMoney(metrics.input_cost + metrics.output_cost),
        wait_time: formatTime(metrics.wait_time),
        // 无样本时均值为 0 占位, 界面按 *_samples===0 显示 "—", 不冒充 0ms。
        avg_duration: formatTime(durationCount > 0 ? durationSum / durationCount : 0),
        avg_first_token: formatTime(ftutCount > 0 ? ftutSum / ftutCount : 0),
        // 输出速度 = 速度样本自己的输出词元 / 速度样本生成耗时(秒), 与单条日志同口径: 流式扣首字等待, 非流式用总耗时。
        // 分子分母同批, 不含历史旧量或失败请求。
        output_speed: formatRate(speedDurationSum > 0 && speedOutputToken > 0 ? speedOutputToken / (speedDurationSum / 1000) : 0),
        speed_duration_sum: formatCount(speedDurationSum),
        speed_output_token: formatCount(speedOutputToken),
        duration_samples: durationCount,
        first_token_samples: ftutCount,
        request_success: formatCount(metrics.request_success),
        request_failed: formatCount(metrics.request_failed),
        request_count: formatCount(metrics.request_success + metrics.request_failed),
    };
}

export interface StatsDaily extends StatsMetrics {
    date: string;
}
export interface StatsDailyResponse {
    max_request_count: number;
    items: StatsDaily[];
}
export interface StatsDailyFormatted extends StatsMetricsFormatted {
    date: string;
}
interface StatsDailyFormattedResponse {
    max_request_count: number;
    items: StatsDailyFormatted[];
}

export interface StatsTotal extends StatsMetrics {
    id: number;
}
type StatsTotalFormatted = StatsMetricsFormatted;

export interface StatsHourly extends StatsMetrics {
    hour: number;
    date: string;
}
interface StatsHourlyFormatted extends StatsMetricsFormatted {
    hour: number;
    date: string;
}

// StatsRankEntry 是按天排名的单条聚合(渠道榜带 channel_id, 模型榜 channel_id 恒为 0)。
export interface StatsRankEntry extends StatsMetrics {
    channel_id: number;
    name: string;
}
// available 语义为「是否有数据来源」; 统计永久化后数据来源恒存在, 恒为 true(字段保留仅为兼容响应结构)。
export interface StatsRankResponse {
    available: boolean;
    channels: StatsRankEntry[];
    models: StatsRankEntry[];
}
export interface StatsRankEntryFormatted extends StatsMetricsFormatted {
    channel_id: number;
    name: string;
}
export interface StatsRankResponseFormatted {
    available: boolean;
    channels: StatsRankEntryFormatted[];
    models: StatsRankEntryFormatted[];
}
/**
 * API Key 统计数据
 */
export interface StatsAPIKey extends StatsMetrics {
    api_key_id: number;
}

export interface StatsAPIKeyFormatted extends StatsMetricsFormatted {
    api_key_id: number;
}

// statsDailyFormattedQueryOptions 统一首页每日统计查询、格式化和刷新策略。
const statsDailyFormattedQueryOptions = queryOptions({
    ...statsDailyQueryOptions,
    select: (data): StatsDailyFormattedResponse => ({
        max_request_count: data.max_request_count,
        items: data.items.map((item): StatsDailyFormatted => ({
            ...formatStatsMetrics(item),
            date: item.date,
        })),
    }),
    refetchInterval: 3600000, // 1 小时
    refetchOnMount: 'always',
});

/**
 * 获取每日统计数据 Hook
 */
export function useStatsDaily() {
    const query = useQuery(statsDailyFormattedQueryOptions);
    return {
        ...query,
        data: query.data?.items,
        maxRequestCount: query.data?.max_request_count ?? 0,
    };
}

// statsHourlyFormattedQueryOptions 统一首页每小时统计查询、格式化和刷新策略。
// 刷新语义随选中日: 今天保持 10 秒实时积累, 历史日是静态快照, 关掉定时刷新。
const statsHourlyFormattedQueryOptions = (date: string) => queryOptions({
    ...statsHourlyQueryOptions(date),
    select: (data) => data.map((item): StatsHourlyFormatted => ({
        ...formatStatsMetrics(item),
        hour: item.hour,
        date: item.date,
    })),
    refetchInterval: date === todayDateStr() ? 10000 : false,// 10 秒
    refetchOnMount: 'always',
});

/**
 * 获取每小时统计数据 Hook; date 为 YYYYMMDD, 历史日返回静态快照。
 */
export function useStatsHourly(date: string) {
    return useQuery(statsHourlyFormattedQueryOptions(date));
}

// statsRankDailyFormattedQueryOptions 统一排名周期视角的查询、格式化和刷新策略; 截止日为今天时保持 30 秒刷新。
const statsRankDailyFormattedQueryOptions = (date: string, days: number) => queryOptions({
    ...statsRankDailyQueryOptions(date, days),
    select: (data): StatsRankResponseFormatted => ({
        available: data.available,
        channels: data.channels.map((entry): StatsRankEntryFormatted => ({
            ...formatStatsMetrics(entry),
            channel_id: entry.channel_id,
            name: entry.name,
        })),
        models: data.models.map((entry): StatsRankEntryFormatted => ({
            ...formatStatsMetrics(entry),
            channel_id: entry.channel_id,
            name: entry.name,
        })),
    }),
    refetchInterval: date === todayDateStr() ? 30000 : false,// 30 秒
    refetchOnMount: 'always',
});

/**
 * 获取周期排名数据 Hook; date 为窗口截止日 YYYYMMDD, days 为天数(默认 1 天), 数据永久留存。
 */
export function useStatsRankDaily(date: string, enabled = true, days = 1) {
    return useQuery({ ...statsRankDailyFormattedQueryOptions(date, days), enabled });
}

// statsTotalFormattedQueryOptions 统一首页总统计查询、格式化和刷新策略。
const statsTotalFormattedQueryOptions = queryOptions({
    ...statsTotalQueryOptions,
    select: (data): StatsTotalFormatted => formatStatsMetrics(data),
    refetchInterval: 10000,// 10 秒
    refetchOnMount: 'always',
});

/**
 * 获取总统计数据 Hook
 */
export function useStatsTotal() {
    return useQuery(statsTotalFormattedQueryOptions);
}



/**
 * 获取 API Key 统计数据列表 Hook
 */
export function useStatsAPIKey() {
    return useQuery({
        queryKey: ['stats', 'apikey'],
        queryFn: () => apiRequest<StatsAPIKey[]>('/api/v1/stats/apikey'),
        select: (data) => data.map((item): StatsAPIKeyFormatted => ({
            ...formatStatsMetrics(item),
            api_key_id: item.api_key_id,
        })),
        refetchInterval: 30000,
        refetchOnMount: 'always',
    });
}
