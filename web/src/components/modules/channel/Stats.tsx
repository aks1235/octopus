import { Fragment, useEffect, useMemo, useRef, useState } from 'react';
import {
    Activity,
    Check,
    CheckCircle2,
    Copy,
    Database,
    DollarSign,
    Download,
    Eye,
    EyeOff,
    FileText,
    Gauge,
    MessageSquare,
    Pencil,
    Share2,
    Timer,
    Trash2,
    X,
} from 'lucide-react';
import { snapdom } from '@zumer/snapdom';
import { toast } from 'sonner';
import { useTranslations } from 'use-intl';
import { type ChannelModelStatsFormatted, type ChannelStatsFormatted, useChannelKeyStats, useDeleteChannel } from '@/api/channel';
import { Balance } from './Balance';
import { PlanQuota } from './PlanQuota';
import { type StatsMetricsFormatted } from '@/api/stats';
import { useMorphingDialog } from '@/components/ui/morphing-dialog';

type FormattedMetric = StatsMetricsFormatted['request_count'];

// 模型统计的排序维度
type ModelSortKey = 'cost' | 'count' | 'tokens';

// 成功率百分比, 无请求时按 0 处理
const successRate = (success: number, failed: number) => {
    const total = success + failed;
    return total > 0 ? (success / total) * 100 : 0;
};

// 缓存命中率: 缓存命中词元 ÷ 输入词元(含命中与写入), 与首页同一口径; 无输入时返回 null, 由展示层给占位符。
const cacheHitRate = (metrics: StatsMetricsFormatted) => metrics.input_token.raw > 0
    ? (metrics.cache_read_token.raw / metrics.input_token.raw) * 100
    : null;

// rateText 渲染命中率: 分母为 0 时显示占位符, 不冒充 0%。
const rateText = (rate: number | null) => rate !== null ? `${rate.toFixed(0)}%` : '-';

// MetricValue 统一渲染数值与单位
function MetricValue({ metric }: { metric: FormattedMetric }) {
    return (
        <span>
            {metric.formatted.value}
            <span className="ml-0.5 text-xs font-normal text-muted-foreground">{metric.formatted.unit}</span>
        </span>
    );
}

// AverageValue 渲染平均值: 没有样本时显示占位符, 不把 0 冒充成真实均值。
function AverageValue({ metric, samples }: { metric: FormattedMetric; samples: number }) {
    if (samples <= 0) return <span className="text-muted-foreground">—</span>;
    return <MetricValue metric={metric} />;
}

// SpeedValue 渲染平均输出速度: 需要成功耗时样本与输出 token 两者都有才显示。
function SpeedValue({ metrics }: { metrics: StatsMetricsFormatted }) {
    if (metrics.speed_duration_sum.raw <= 0 || metrics.speed_output_token.raw <= 0) {
        return <span className="text-muted-foreground">—</span>;
    }
    return <MetricValue metric={metrics.output_speed} />;
}

// KeyStatsPanel 渠道统计的凭据维度区块: 逐凭据展示与渠道/模型统计同口径的累计计数。
// 数据单独成查询: 凭据统计只在统计页用得上, 不随渠道列表下发; 五列指标与模型行同形, 两处读法一致。
function KeyStatsPanel({ channelId }: { channelId: number }) {
    const t = useTranslations('channel.stats');
    const { data: keys } = useChannelKeyStats(channelId);

    // 凭据行只在数据到位后出现; 没有凭据的渠道(理论少见)不渲染区块。
    if (!keys || keys.length === 0) return null;

    return (
        <section className="flex shrink-0 flex-col gap-2 pt-2">
            <div className="flex min-h-6 items-center">
                <h4 className="flex items-center gap-2 text-xs font-semibold uppercase tracking-wider text-muted-foreground">
                    {t('keys')}
                    <span className="tabular-nums">({keys.length})</span>
                </h4>
            </div>
            <ul className="grid gap-2">
                {keys.map((channelKey) => {
                    const metrics = channelKey.formatted;
                    return (
                        <li
                            key={channelKey.key_id}
                            className="flex flex-wrap items-center gap-x-4 gap-y-1 rounded-2xl border bg-card p-3"
                        >
                            <div className="flex min-w-0 flex-1 items-center gap-2">
                                <span className="truncate text-sm font-medium text-card-foreground">
                                    {channelKey.key_name}
                                </span>
                                {/* 禁用凭据不参与选路但统计保留, 徽标区分展示状态而不隐藏行。 */}
                                {!channelKey.enabled && (
                                    <span className="shrink-0 rounded-full bg-muted px-2 py-0.5 text-[10px] text-muted-foreground">
                                        {t('keyDisabled')}
                                    </span>
                                )}
                            </div>
                            <div className="flex shrink-0 flex-wrap items-center gap-x-4 gap-y-1 text-xs tabular-nums">
                                <span className="flex items-center gap-1">
                                    <MessageSquare className="size-3.5 shrink-0 text-chart-1" />
                                    <MetricValue metric={metrics.request_count} />
                                </span>
                                <span className="flex items-center gap-1">
                                    <CheckCircle2 className="size-3.5 shrink-0 text-accent" />
                                    <span>
                                        {successRate(metrics.request_success.raw, metrics.request_failed.raw).toFixed(0)}%
                                    </span>
                                </span>
                                <span className="flex items-center gap-1">
                                    <FileText className="size-3.5 shrink-0 text-chart-3" />
                                    <MetricValue metric={metrics.total_token} />
                                </span>
                                <span className="flex items-center gap-1">
                                    <Database className="size-3.5 shrink-0 text-chart-2" />
                                    <span>{rateText(cacheHitRate(metrics))}</span>
                                </span>
                                <span className="flex items-center gap-1">
                                    <DollarSign className="size-3.5 shrink-0 text-chart-5" />
                                    <MetricValue metric={metrics.total_cost} />
                                </span>
                                <span className="flex items-center gap-1">
                                    <Timer className="size-3.5 shrink-0 text-chart-4" />
                                    <AverageValue metric={metrics.avg_first_token} samples={metrics.first_token_samples} />
                                </span>
                                <span className="flex items-center gap-1">
                                    <Gauge className="size-3.5 shrink-0 text-chart-4" />
                                    <SpeedValue metrics={metrics} />
                                </span>
                            </div>
                        </li>
                    );
                })}
            </ul>
        </section>
    );
}


// RetiredModelsPanel 展示上游已下架的模型: 它们不再参与选路, 但下线前的调用账仍然有效。
// 单独成块而不并进模型排行: 排行只取前五名, 历史账混进去会被挤掉, 也容易被误读成"还能调用"。
// 数据来自后端归档账本(ChannelModelRetired): 对账删除模型前先把统计落到那里, 故不随上游清单变动而消失。
function RetiredModelsPanel({ models }: { models: ChannelModelStatsFormatted[] }) {
    const t = useTranslations('channel.stats');
    const [expanded, setExpanded] = useState(false);
    if (models.length === 0) return null;

    // 默认只列费用最高的三条: 这一块是补充信息, 不该把弹窗撑得过长。
    const visible = expanded ? models : models.slice(0, 3);

    return (
        <section className="flex shrink-0 flex-col gap-2 pt-2">
            <div className="flex min-h-6 flex-wrap items-center gap-x-2 gap-y-1">
                <h4 className="flex items-center gap-2 text-xs font-semibold uppercase tracking-wider text-muted-foreground">
                    {t('retired')}
                    <span className="tabular-nums">({models.length})</span>
                </h4>
                <span className="text-[11px] text-muted-foreground/60">{t('retiredHint')}</span>
            </div>
            <ul className="grid gap-2">
                {visible.map((model) => {
                    const metrics = model.formatted;
                    return (
                        <li
                            key={`retired-${model.model_id}`}
                            className="flex flex-wrap items-center gap-x-4 gap-y-1 rounded-2xl border border-dashed bg-muted/30 p-3"
                        >
                            <div className="flex min-w-0 flex-1 flex-wrap items-center gap-2">
                                <span className="truncate text-sm font-medium text-muted-foreground">{model.model_name}</span>
                                {/* 下线时间是这张账的唯一时间线索, 与当期在用的模型区分开。 */}
                                <span className="shrink-0 rounded-full bg-muted px-2 py-0.5 text-[10px] text-muted-foreground">
                                    {t('retiredSince', { date: new Date(model.retired_at * 1000).toLocaleDateString() })}
                                </span>
                            </div>
                            <div className="flex shrink-0 flex-wrap items-center gap-x-4 gap-y-1 text-xs tabular-nums text-muted-foreground">
                                <span className="flex items-center gap-1">
                                    <MessageSquare className="size-3.5 shrink-0 text-chart-1" />
                                    <MetricValue metric={metrics.request_count} />
                                </span>
                                <span className="flex items-center gap-1">
                                    <CheckCircle2 className="size-3.5 shrink-0 text-accent" />
                                    <span>{successRate(metrics.request_success.raw, metrics.request_failed.raw).toFixed(0)}%</span>
                                </span>
                                <span className="flex items-center gap-1">
                                    <FileText className="size-3.5 shrink-0 text-chart-3" />
                                    <MetricValue metric={metrics.total_token} />
                                </span>
                                <span className="flex items-center gap-1">
                                    <DollarSign className="size-3.5 shrink-0 text-chart-5" />
                                    <MetricValue metric={metrics.total_cost} />
                                </span>
                                <span className="flex items-center gap-1">
                                    <Database className="size-3.5 shrink-0 text-chart-2" />
                                    <span>{rateText(cacheHitRate(metrics))}</span>
                                </span>
                                <span className="flex items-center gap-1">
                                    <Timer className="size-3.5 shrink-0 text-chart-4" />
                                    <AverageValue metric={metrics.avg_first_token} samples={metrics.first_token_samples} />
                                </span>
                                <span className="flex items-center gap-1">
                                    <Gauge className="size-3.5 shrink-0 text-chart-4" />
                                    <SpeedValue metrics={metrics} />
                                </span>
                            </div>
                        </li>
                    );
                })}
            </ul>
            {models.length > 3 && (
                <button
                    type="button"
                    onClick={() => setExpanded(!expanded)}
                    className="self-start text-xs text-muted-foreground/70 transition-colors hover:text-foreground"
                >
                    {expanded ? t('collapse') : t('showAll', { count: models.length })}
                </button>
            )}
        </section>
    );
}

// ChannelStats 展示单个渠道的汇总指标与模型排行, 布局随容器宽度自适应, 并可导出为分享图
// 统计自带渠道名称与模型清单, 由 /channel/stats 一并给出
// 渠道的编辑与删除入口也在此: 卡片只负责打开弹窗, 需要看清指标后才动手的操作都收在头部
export function ChannelStats({ channel, onEdit }: {
    channel: ChannelStatsFormatted;
    onEdit: () => void; // 切换同一弹窗到编辑表单。
}) {
    const t = useTranslations('channel.stats');
    const tCommon = useTranslations('common');
    const { setIsOpen } = useMorphingDialog();
    const deleteChannel = useDeleteChannel();
    const [modelSort, setModelSort] = useState<ModelSortKey>('cost');
    // 隐藏渠道名称, 分享图也跟随此状态
    const [isNameHidden, setIsNameHidden] = useState(false);
    // 删除需二次确认, 确认态下换成取消与确认两个键
    const [isConfirmingDelete, setIsConfirmingDelete] = useState(false);
    const [isSharing, setIsSharing] = useState(false);
    // 分享图预览, url 用于展示, blob 用于复制和下载
    const [preview, setPreview] = useState<{ url: string; blob: Blob } | null>(null);
    // 分享截图的源节点
    const contentRef = useRef<HTMLDivElement>(null);
    const metrics = channel.formatted;
    // 缓存命中率是渠道成本的关键侧面: 上游命中九成以上时, 实际单价与名义单价差一个量级。
    const cacheRate = cacheHitRate(metrics);
    const cacheRateText = cacheRate !== null ? cacheRate.toFixed(1) : '—';

    // 预览关闭或组件卸载时释放临时对象 URL
    useEffect(() => () => {
        if (preview) URL.revokeObjectURL(preview.url);
    }, [preview]);

    // 渠道汇总指标, 次要行承载成功率与输入/输出明细
    const summary: { icon: React.ReactNode; label: string; value: React.ReactNode; sub?: React.ReactNode }[] = [
        {
            icon: <Activity className="size-3.5 text-chart-1" />,
            label: t('totalRequests'),
            value: <MetricValue metric={metrics.request_count} />,
            sub: (
                <>
                    <span className="text-accent">{metrics.request_success.formatted.value}</span>
                    <span className="text-muted-foreground/40">/</span>
                    <span className="text-destructive">{metrics.request_failed.formatted.value}</span>
                    <span className="text-muted-foreground/40">·</span>
                    <span>{successRate(metrics.request_success.raw, metrics.request_failed.raw).toFixed(1)}%</span>
                </>
            ),
        },
        {
            icon: <FileText className="size-3.5 text-chart-3" />,
            label: t('totalToken'),
            value: <MetricValue metric={metrics.total_token} />,
            sub: (
                <>
                    <span>↓ {metrics.input_token.formatted.value}{metrics.input_token.formatted.unit}</span>
                    <span>↑ {metrics.output_token.formatted.value}{metrics.output_token.formatted.unit}</span>
                </>
            ),
        },
        {
            icon: <Database className="size-3.5 text-chart-2" />,
            label: t('cacheHitRate'),
            value: (
                <span>
                    {cacheRateText}
                    {cacheRate !== null && <span className="ml-0.5 text-xs font-normal text-muted-foreground">%</span>}
                </span>
            ),
            // 副行给构成: 命中量与新增输入, 两者相加即总输入, 口径与首页一致。
            sub: (
                <>
                    <span>{t('cacheRead')} {metrics.cache_read_token.formatted.value}{metrics.cache_read_token.formatted.unit}</span>
                    <span>{t('newInput')} {metrics.new_input_token.formatted.value}{metrics.new_input_token.formatted.unit}</span>
                </>
            ),
        },
        {
            icon: <DollarSign className="size-3.5 text-chart-5" />,
            label: t('totalCost'),
            value: <MetricValue metric={metrics.total_cost} />,
            sub: (
                <>
                    <span>↓ {metrics.input_cost.formatted.value}{metrics.input_cost.formatted.unit}</span>
                    <span>↑ {metrics.output_cost.formatted.value}{metrics.output_cost.formatted.unit}</span>
                </>
            ),
        },
        {
            icon: <Timer className="size-3.5 text-primary" />,
            label: t('avgFirstToken'),
            value: <AverageValue metric={metrics.avg_first_token} samples={metrics.first_token_samples} />,
            // 总耗时受输出长度影响, 只作为附加信息; 输出速度按生成耗时加权(流式扣首字等待), 方便横向比较。
            sub: (
                <>
                    <span className="whitespace-nowrap">
                        {t('avgDuration')} <AverageValue metric={metrics.avg_duration} samples={metrics.duration_samples} />
                    </span>
                    <span className="text-muted-foreground/40">·</span>
                    <span className="whitespace-nowrap">
                        {t('outputSpeed')} <SpeedValue metrics={metrics} />
                    </span>
                </>
            ),
        },
    ];

    // 已下线模型: 上游清单里已不存在, 只保留下线前的累计(后端 ChannelModelRetired 归档)。
    // 按费用降序, 先列"贡献最大但已经没了"的, 便于判断换掉的模型值不值。
    const retiredModels = useMemo(
        () => channel.models
            .filter((channelModel) => channelModel.retired)
            .sort((a, b) => b.formatted.total_cost.raw - a.formatted.total_cost.raw),
        [channel.models],
    );

    // 模型级统计: 按当前维度排序并计算占比, 各项格式化已由查询层完成; 已下线模型另成一块, 不进排行
    const modelStats = useMemo(() => {
        const items = channel.models.filter((channelModel) => !channelModel.retired).map((channelModel) => {
            const { formatted } = channelModel;
            return {
                id: channelModel.model_id,
                name: channelModel.model_name,
                weight: modelSort === 'cost'
                    ? formatted.total_cost.raw
                    : modelSort === 'tokens' ? formatted.total_token.raw : formatted.request_count.raw,
                rate: successRate(formatted.request_success.raw, formatted.request_failed.raw),
                cacheRate: cacheHitRate(formatted),
                avgFirstToken: formatted.avg_first_token,
                firstTokenSamples: formatted.first_token_samples,
                metrics: formatted,
                count: formatted.request_count,
                tokens: formatted.total_token,
                cost: formatted.total_cost,
            };
        });

        const total = items.reduce((sum, item) => sum + item.weight, 0);
        return items
            .sort((a, b) => b.weight - a.weight || a.name.localeCompare(b.name))
            .map((item) => ({ ...item, share: total > 0 ? (item.weight / total) * 100 : 0 }));
    }, [channel.models, modelSort]);

    const sortOptions: { key: ModelSortKey; label: string }[] = [
        { key: 'cost', label: t('sortByCost') },
        { key: 'count', label: t('sortByCount') },
        { key: 'tokens', label: t('sortByTokens') },
    ];

    // 把统计区克隆进屏外的固定宽度卡片再截图, 容器查询使分享图不受当前屏幕宽度影响
    const handleShare = async () => {
        if (!contentRef.current) return;

        const stage = document.createElement('div');
        stage.className = 'rounded-3xl bg-card px-4 py-2 text-card-foreground';
        // 宽度与桌面端弹窗卡片一致, 定位到屏外避免闪动
        Object.assign(stage.style, { position: 'fixed', top: '0', left: '-10000px', width: '768px' });
        stage.appendChild(contentRef.current.cloneNode(true));
        document.body.appendChild(stage);

        setIsSharing(true);
        try {
            const blob = await snapdom.toBlob(stage, {
                type: 'png',
                scale: 2,
                embedFonts: true,
                exclude: ['[data-share-exclude]'],
                excludeMode: 'remove',
            });
            setPreview({ url: URL.createObjectURL(blob), blob });
        } catch (error) {
            toast.error(error instanceof Error ? error.message : String(error));
        } finally {
            stage.remove();
            setIsSharing(false);
        }
    };

    const handleCopyImage = async () => {
        if (!preview) return;
        try {
            await navigator.clipboard.write([new ClipboardItem({ 'image/png': preview.blob })]);
            toast.success(tCommon('copy.success'));
        } catch {
            toast.error(tCommon('copy.failed'));
        }
    };

    const handleDownloadImage = () => {
        if (!preview) return;
        const link = document.createElement('a');
        link.href = preview.url;
        link.download = `channel-${channel.channel_id}.png`;
        link.click();
    };

    return (
        // 撑满弹窗给定的高度, 两列各自拉伸填满; 内容更高时(窄屏堆成一列)继续增长, 由外层滚动。
        // 高度不能写成 @2xl/stats:h-full: 容器查询只能由祖先容器回答, 这里自己声明了 @container/stats, 查不到自己。
        // min-h-full 在分享用的屏外容器里取不到确定高度, 退化为 0, 不影响分享图。
        <div ref={contentRef} className="@container/stats cursor-default flex min-h-full flex-col">
            {/* 套餐额度置顶: 订阅制套餐的余量决定"这个渠道还能不能跑", 比历史累计更该先被看到。
                未配置或未采到数据时组件自身返回 null, 不占位。 */}
            <PlanQuota channelId={channel.channel_id} />
            {/* 官方 DeepSeek 渠道才有余额; 组件自己判断厂商, 其他渠道不渲染。 */}
            <Balance channelId={channel.channel_id} />
            <div className="grid flex-1 gap-4 @2xl/stats:grid-cols-[minmax(0,260px)_minmax(0,1fr)]">
                {/* 左列: 渠道汇总 */}
                <section className="flex min-h-0 flex-col gap-2">
                    {/* min-h-6 由最高的子元素(size-6 图标按钮)决定, 不锁死上限;
                        与右列表头取同一下限, 两列的卡片顶边才对齐。 */}
                    <div className="flex min-h-6 items-center gap-1">
                        <h3 className={`truncate text-xs font-semibold tracking-wider text-muted-foreground ${isNameHidden ? 'select-none blur-[3px]' : ''}`}>
                            {channel.channel_name}
                        </h3>
                        <div data-share-exclude className="flex shrink-0 items-center">
                            <button
                                type="button"
                                onClick={() => setIsNameHidden(!isNameHidden)}
                                aria-pressed={isNameHidden}
                                className="flex size-6 items-center justify-center rounded-md text-muted-foreground/60 transition-colors hover:text-foreground disabled:opacity-50"
                            >
                                {isNameHidden ? <EyeOff className="size-3.5" /> : <Eye className="size-3.5" />}
                            </button>
                            <button type="button" onClick={handleShare} disabled={isSharing} className="flex size-6 items-center justify-center rounded-md text-muted-foreground/60 transition-colors hover:text-foreground disabled:opacity-50">
                                <Share2 className="size-3.5" />
                            </button>
                            {isConfirmingDelete ? (
                                <>
                                    <button
                                        type="button"
                                        onClick={() => setIsConfirmingDelete(false)}
                                        aria-label={t('cancel')}
                                        className="flex size-6 items-center justify-center rounded-md text-muted-foreground/60 transition-colors hover:text-foreground"
                                    >
                                        <X className="size-3.5" />
                                    </button>
                                    {/* 删除成功后该渠道已不存在, 连带关掉弹窗 */}
                                    <button
                                        type="button"
                                        onClick={() => deleteChannel.mutate(channel.channel_id, {
                                            onSuccess: () => setIsOpen(false),
                                        })}
                                        disabled={deleteChannel.isPending}
                                        aria-label={t('confirmDelete')}
                                        className="flex size-6 items-center justify-center rounded-md text-destructive transition-colors hover:text-destructive/70 disabled:opacity-50"
                                    >
                                        <Check className="size-3.5" />
                                    </button>
                                </>
                            ) : (
                                <>
                                    <button
                                        type="button"
                                        onClick={onEdit}
                                        aria-label={t('edit')}
                                        className="flex size-6 items-center justify-center rounded-md text-muted-foreground/60 transition-colors hover:text-foreground"
                                    >
                                        <Pencil className="size-3.5" />
                                    </button>
                                    <button
                                        type="button"
                                        onClick={() => setIsConfirmingDelete(true)}
                                        aria-label={t('delete')}
                                        className="flex size-6 items-center justify-center rounded-md text-muted-foreground/60 transition-colors hover:text-destructive"
                                    >
                                        <Trash2 className="size-3.5" />
                                    </button>
                                </>
                            )}
                        </div>
                    </div>
                    {/* 宽屏下五项各占五分之一列高: 行数与 summary 的项数一致, 等分由 grid-rows-5 表达, 与右侧五行模型对齐。 */}
                    <dl className="grid grid-cols-2 gap-2 @md/stats:grid-cols-3 @2xl/stats:flex-1 @2xl/stats:grid-cols-1 @2xl/stats:grid-rows-5">
                        {summary.map(({ icon, label, value, sub }) => (
                            <div key={label} className="flex flex-col rounded-2xl border bg-card p-2.5">
                                <dt className="flex items-center gap-1.5 text-xs text-muted-foreground">
                                    {icon}
                                    <span className="truncate">{label}</span>
                                </dt>
                                <dd className="mt-auto pt-1.5 text-right">
                                    <span className="block text-lg font-bold tabular-nums text-card-foreground">{value}</span>
                                    {sub && (
                                        <span className="mt-0.5 flex flex-wrap items-center justify-end gap-x-2 text-[11px] tabular-nums text-muted-foreground">
                                            {sub}
                                        </span>
                                    )}
                                </dd>
                            </div>
                        ))}
                    </dl>
                </section>

                {/* 右列: 模型统计, 仅列出当前维度下的前五名 */}
                <section className="flex min-h-0 flex-col gap-2">
                    {/* 与左列表头取同一下限, 两列的卡片顶边才对齐。 */}
                    <div className="flex min-h-6 items-center justify-between gap-2">
                        <h4 className="flex items-center gap-2 text-xs font-semibold uppercase tracking-wider text-muted-foreground">
                            {t('models')}
                            <span className="tabular-nums">({modelStats.length})</span>
                        </h4>
                        <div className="flex shrink-0 items-center text-xs">
                            {sortOptions.map(({ key, label }, index) => (
                                <Fragment key={key}>
                                    {index > 0 && <span aria-hidden="true" className="mx-1 text-muted-foreground/40">/</span>}
                                    <button
                                        type="button"
                                        onClick={() => setModelSort(key)}
                                        aria-pressed={modelSort === key}
                                        className={`transition-colors ${modelSort === key
                                            ? 'font-medium text-foreground'
                                            : 'text-muted-foreground/50 hover:text-muted-foreground'}`}
                                    >
                                        {label}
                                    </button>
                                </Fragment>
                            ))}
                        </div>
                    </div>

                    {/* 宽屏下五项等分右列剩余高度, 与左列同为 grid 等分; 窄屏按内容取高。
                        行数固定为 5 而不是随模型数变化: 不足 5 个时行高仍按五等分, 两列的卡片高度才一致;
                        超出的模型不显示, 这里是排行摘要而非完整列表。 */}
                    {modelStats.length === 0 ? (
                        <div className="flex items-center justify-center rounded-2xl border bg-card p-6 text-center text-xs text-muted-foreground @2xl/stats:flex-1">
                            {t('noModels')}
                        </div>
                    ) : (
                        <ul className="grid gap-2 @2xl/stats:flex-1 @2xl/stats:grid-rows-5">
                            {modelStats.slice(0, 5).map((model) => (
                                <li
                                    key={model.id}
                                    className="grid gap-2 rounded-2xl border bg-card p-3 @md/stats:grid-cols-[minmax(0,1fr)_auto] @md/stats:items-center @md/stats:gap-4"
                                >
                                    <div className="min-w-0 space-y-1.5">
                                        <span className="block truncate text-sm font-medium text-card-foreground">{model.name}</span>
                                        <div className="flex items-center gap-2">
                                            <div className="h-1.5 flex-1 overflow-hidden rounded-full bg-muted">
                                                <div className="h-full rounded-full bg-primary" style={{ width: `${model.share}%` }} />
                                            </div>
                                            <span className="w-8 shrink-0 text-right text-[10px] tabular-nums text-muted-foreground">
                                                {model.share.toFixed(0)}%
                                            </span>
                                        </div>
                                    </div>

                                    <div className="grid grid-cols-2 gap-x-3 gap-y-1 text-xs tabular-nums @md/stats:w-96 @md/stats:grid-cols-7 @md/stats:gap-x-2">
                                        <div className="flex items-center gap-1">
                                            <MessageSquare className="size-3.5 shrink-0 text-chart-1" />
                                            <MetricValue metric={model.count} />
                                        </div>
                                        <div className="flex items-center gap-1">
                                            <CheckCircle2 className="size-3.5 shrink-0 text-accent" />
                                            <span>{model.rate.toFixed(0)}%</span>
                                        </div>
                                        <div className="flex items-center gap-1">
                                            <FileText className="size-3.5 shrink-0 text-chart-3" />
                                            <MetricValue metric={model.tokens} />
                                        </div>
                                        <div className="flex items-center gap-1">
                                            <DollarSign className="size-3.5 shrink-0 text-chart-5" />
                                            <MetricValue metric={model.cost} />
                                        </div>
                                        <div className="flex items-center gap-1">
                                            <Database className="size-3.5 shrink-0 text-chart-2" />
                                            <span>{rateText(model.cacheRate)}</span>
                                        </div>
                                        <div className="flex items-center gap-1">
                                            <Timer className="size-3.5 shrink-0 text-chart-4" />
                                            <AverageValue metric={model.avgFirstToken} samples={model.firstTokenSamples} />
                                        </div>
                                        <div className="flex items-center gap-1">
                                            <Gauge className="size-3.5 shrink-0 text-chart-4" />
                                            <SpeedValue metrics={model.metrics} />
                                        </div>
                                    </div>
                                </li>
                            ))}
                        </ul>
                    )}
                </section>
            </div>

            {/* 已下线模型的历史账: 上游清单变动不影响已发生的调用, 这块是"渠道到底产出过多少"的另一半 */}
            <RetiredModelsPanel models={retiredModels} />

            {/* 凭据维度: 渠道与模型统计之外的第三个口径, 追加在两列网格下方随弹窗滚动 */}
            <KeyStatsPanel channelId={channel.channel_id} />

            {/* 分享图预览: 覆盖整张弹窗卡片 */}
            {preview && (
                <div className="absolute inset-0 z-30 flex flex-col items-center justify-center gap-3 rounded-3xl bg-card/95 p-4 backdrop-blur-sm">
                    <img
                        src={preview.url}
                        alt=""
                        className="max-h-[70vh] min-h-0 w-auto max-w-full rounded-2xl border border-border object-contain"
                    />
                    <div className="flex shrink-0 items-center gap-2">
                        <button type="button" onClick={handleCopyImage} className="flex size-10 items-center justify-center rounded-xl border border-border bg-card text-muted-foreground transition-colors hover:text-foreground active:scale-95">
                            <Copy className="size-4" />
                        </button>
                        <button type="button" onClick={handleDownloadImage} className="flex size-10 items-center justify-center rounded-xl border border-border bg-card text-muted-foreground transition-colors hover:text-foreground active:scale-95">
                            <Download className="size-4" />
                        </button>
                        <button type="button" onClick={() => setPreview(null)} className="flex size-10 items-center justify-center rounded-xl border border-border bg-card text-muted-foreground transition-colors hover:text-foreground active:scale-95">
                            <X className="size-4" />
                        </button>
                    </div>
                </div>
            )}
        </div>
    );
}
