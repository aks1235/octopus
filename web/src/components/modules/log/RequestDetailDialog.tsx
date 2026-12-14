import { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { useTranslations } from 'use-intl';
import { Loader2, Send, MessageSquare, AlertCircle, ChevronDown, Clock, Coins, Gauge, RotateCw, CheckCircle2, XCircle } from 'lucide-react';
import { motion, AnimatePresence } from 'motion/react';
import { getLogDetail, useLogSession } from '@/api/log-history';
import {
    DialogRoot,
    DialogContent,
    DialogHeader,
    DialogTitle,
    DialogDescription,
} from '@/components/ui/dialog';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { FullContentBody, SimpleContentBody } from '@/components/modules/log/ContentBody';
import { cn, formatRate, outputSpeed } from '@/lib/utils';

/**
 * 可复用的「单条请求详情」受控弹窗。
 *
 * 设计取舍:log 页的详情渲染构建在 MorphingDialog 之上(context 门控 + 布局动画),
 * 跨页复用需解开 morph 耦合,回归面大。本组件自含渲染:用 getLogDetail(requestId)
 * 拿同一份数据,以同款 JsonView 主题渲染,不改上游 Item.tsx,零回归。
 *
 * 数据层用 react-query(项目惯用法),避免 effect 内同步 setState。
 */
export interface RequestDetailDialogProps {
    open: boolean;
    onOpenChange: (open: boolean) => void;
    requestId: number | null;
    /** 点「同会话前序」里的某一条时回调, 由调用方把 requestId 切过去; 不传则只展示不跳转。 */
    onNavigate?: (id: number) => void;
}

// formatSizeBytes/lastMessageOf/简洁档与全量档视图已抽到 log/ContentBody 共用模块,
// 与实时详情弹窗(Item.tsx)保持单一实现。
export function RequestDetailDialog({ open, onOpenChange, requestId, onNavigate }: RequestDetailDialogProps) {
    const t = useTranslations('log.card');
    const tLog = useTranslations('log.channelAttempts');
    // 简洁模式(默认)不渲染请求体; 「查看请求体」开启后进入调试档, 记忆于会话内即可(不持久化)。
    const [showRequestBody, setShowRequestBody] = useState(false);
    // 响应体同理: 默认简洁档(大小摘要), 按需展开全量, 收起即卸载。
    const [showResponseBody, setShowResponseBody] = useState(false);
    const [debugExpanded, setDebugExpanded] = useState(false);

    // 弹窗打开且有 requestId 时下拉单条详情;关闭则禁用查询(不占请求)。
    // queryKey 挂在 ['log-history'] 前缀下: 清空历史(invalidate ['log-history'])时缓存详情一并失效。
    const detailQuery = useQuery({
        queryKey: ['log-history', 'detail', requestId],
        enabled: open && requestId != null,
        queryFn: () => getLogDetail(requestId as number),
        staleTime: 30_000,
    });

    const detail = detailQuery.data ?? null;
    const loading = detailQuery.isLoading;
    const error = detailQuery.isError;

    // 同会话前序: delta 档只存本轮新增, 完整对话要顺着这里往前翻。
    // 非 chat 请求没有会话指纹, 服务端返回空数组, 这里自然不渲染。
    const sessionQuery = useLogSession(requestId, open && detail != null);
    const sessionPrev = sessionQuery.data ?? [];
    const sessionPrevShown = sessionPrev.slice(-12);

    // 输出速度由落库字段推导, 无输出 token 或分母无效时不展示。
    const speed = detail ? outputSpeed(detail.output_tokens, detail.use_time, detail.ftut) : null;
    const speedText = speed !== null ? formatRate(speed).formatted : null;

    return (
        <DialogRoot open={open} onOpenChange={onOpenChange}>
            <DialogContent className="!max-w-[calc(100vw-2rem)] md:!max-w-[80vw] !w-full h-[calc(100vh-2rem)] !p-0 !gap-0 flex flex-col overflow-hidden">
                <DialogHeader className="px-6 py-4 border-b border-border shrink-0">
                    <DialogTitle className="text-sm flex items-center gap-2">
                        <span>{tLog('requestTitle')}</span>
                        {requestId != null && (
                            <Badge variant="secondary" className="text-xs font-mono">#{requestId}</Badge>
                        )}
                    </DialogTitle>
                    <DialogDescription className="sr-only">{tLog('requestTitle')}</DialogDescription>
                </DialogHeader>

                {loading && (
                    <div className="flex-1 flex items-center justify-center">
                        <Loader2 className="h-6 w-6 text-muted-foreground animate-spin" />
                    </div>
                )}
                {error && !loading && (
                    <div className="flex-1 flex items-center justify-center text-sm text-muted-foreground">
                        {tLog('loadFailed')}
                    </div>
                )}

                {!loading && !error && detail && (
                    <div className="flex-1 min-h-0 flex flex-col gap-3 p-6 overflow-hidden">
                        {/* 顶部指标条 */}
                        <div className="flex flex-wrap items-center gap-2 text-xs shrink-0">
                            <Badge variant="secondary" className="gap-1" title={t('tipDuration')}>
                                <Clock className="size-3" /> {detail.use_time}ms
                            </Badge>
                            <Badge variant="secondary" title={`${t('tipPrompt')} / ${t('tipCompletion')}`}>
                                {detail.input_tokens.toLocaleString()} → {detail.output_tokens.toLocaleString()} {t('tokens')}
                            </Badge>
                            {speedText && (
                                <Badge variant="secondary" className="gap-1" title={t('tipSpeed')}>
                                    <Gauge className="size-3" /> {speedText.value} {speedText.unit}
                                </Badge>
                            )}
                            <Badge variant="secondary" className="gap-1" title={t('tipCost')}>
                                <Coins className="size-3" /> ${detail.cost.toFixed(4)}
                            </Badge>
                            <span className="text-muted-foreground ml-auto truncate">{detail.request_model_name}</span>
                        </div>

                        {detail.error && (
                            <div className="shrink-0 rounded-xl border border-destructive/40 bg-destructive/10 p-3 text-xs">
                                <div className="flex items-center gap-1.5 font-medium text-destructive mb-1">
                                    <AlertCircle className="size-3.5" /> {t('errorInfo')}
                                </div>
                                <pre className="whitespace-pre-wrap break-words text-destructive/90 font-mono">{detail.error}</pre>
                            </div>
                        )}

                        {/* 双栏请求/响应 */}
                        <div className="grid grid-cols-1 md:grid-cols-2 gap-3 min-h-0 flex-1">
                            <div className="flex flex-col rounded-2xl border border-border bg-muted/30 overflow-hidden min-h-0">
                                <div className="flex items-center gap-2 px-3 py-2.5 border-b border-border bg-muted/50 shrink-0">
                                    <Send className="size-4 text-green-500" />
                                    <span className="text-sm font-medium">{t('requestContent')}</span>
                                    {/* delta 档只存了本轮新增: 就地标出来, 免得看成"请求体就这么短"。 */}
                                    {detail.content_kind === 'delta' && (
                                        <Badge variant="outline" className="text-[10px] px-1.5 py-0" title={t('deltaOnlyHint')}>
                                            {t('scopeNew')}
                                        </Badge>
                                    )}
                                    {/* 展开后提供收起入口; 收起即卸载请求体渲染, 不保留 DOM。 */}
                                    {showRequestBody && (
                                        <Button
                                            variant="ghost"
                                            size="sm"
                                            className="ml-auto h-6 rounded-lg px-2 text-xs text-muted-foreground"
                                            onClick={() => setShowRequestBody(false)}
                                        >
                                            {t('hideRequestBody')}
                                        </Button>
                                    )}
                                </div>
                                <div className="flex-1 overflow-auto min-h-0">
                                    {showRequestBody && detail.request_content ? (
                                        // 调试档: 渲染完整请求体(与现状一致的 JsonView 折叠视图)。
                                        <FullContentBody content={detail.request_content} className="p-3 overflow-auto h-full" />
                                    ) : detail.request_content ? (
                                        // 简洁档: JSON.parse 便宜(卡顿根因在渲染几千条消息的 DOM), 只渲染
                                        // messages 最后一条(本次请求新增的用户输入)与消息总数; 解析失败或
                                        // 无 messages 结构(embeddings 等)退回大小摘要。全量仍走「查看请求体」。
                                        <SimpleContentBody
                                            content={detail.request_content}
                                            onViewFull={() => setShowRequestBody(true)}
                                        />
                                    ) : (
                                        <div className="p-4 text-sm text-muted-foreground">{t('noRequestContent')}</div>
                                    )}
                                </div>
                                {/* 同会话前序: 一条条点回去就是完整的对话链路; 只列 id, 正文仍按需单条拉。 */}
                                {sessionPrev.length > 0 && (
                                    <div className="flex shrink-0 items-center gap-2 overflow-x-auto border-t border-border bg-muted/20 px-3 py-2">
                                        <span className="shrink-0 text-xs text-muted-foreground">{t('sessionPrev')}</span>
                                        {sessionPrevShown.map((entry) => (
                                            onNavigate ? (
                                                <Button
                                                    key={entry.id}
                                                    variant="outline"
                                                    size="sm"
                                                    className="h-6 shrink-0 rounded-lg px-2 font-mono text-[11px]"
                                                    onClick={() => onNavigate(entry.id)}
                                                >
                                                    #{entry.id}
                                                </Button>
                                            ) : (
                                                <Badge key={entry.id} variant="outline" className="shrink-0 font-mono text-[11px]">
                                                    #{entry.id}
                                                </Badge>
                                            )
                                        ))}
                                        {sessionPrev.length > sessionPrevShown.length && (
                                            <span className="shrink-0 text-xs text-muted-foreground">
                                                +{sessionPrev.length - sessionPrevShown.length}
                                            </span>
                                        )}
                                    </div>
                                )}
                            </div>
                            <div className="flex flex-col rounded-2xl border border-border bg-muted/30 overflow-hidden min-h-0">
                                <div className="flex items-center gap-2 px-3 py-2.5 border-b border-border bg-muted/50 shrink-0">
                                    <MessageSquare className="size-4 text-purple-500" />
                                    <span className="text-sm font-medium">{t('responseContent')}</span>
                                    {/* 与请求区同款: 展开后提供收起入口; 收起即卸载全量视图, 不保留 DOM。 */}
                                    {showResponseBody && (
                                        <Button
                                            variant="ghost"
                                            size="sm"
                                            className="ml-auto h-6 rounded-lg px-2 text-xs text-muted-foreground"
                                            onClick={() => setShowResponseBody(false)}
                                        >
                                            {t('hideResponseBody')}
                                        </Button>
                                    )}
                                </div>
                                <div className="flex-1 overflow-auto min-h-0">
                                    {showResponseBody && detail.response_content ? (
                                        // 调试档: 完整响应体, JsonView 参数与容器与改前一致(仅改为按需挂载)。
                                        <FullContentBody content={detail.response_content} className="p-3 overflow-auto h-full" />
                                    ) : detail.response_content ? (
                                        // 简洁档(默认): 响应体不是 messages 数组, 只给大小摘要与「查看响应体」
                                        // 入口, 零解析; 全量仍走按钮按需展开。
                                        <SimpleContentBody
                                            content={detail.response_content}
                                            mode="response"
                                            onViewFull={() => setShowResponseBody(true)}
                                        />
                                    ) : (
                                        <div className="p-4 text-sm text-muted-foreground">{t('noResponseContent')}</div>
                                    )}
                                </div>
                            </div>
                        </div>

                        {/* 故障转移链路: 逐次尝试的渠道/协议/状态/耗时/失败原因, 请求经历了几轮一目了然。 */}
                        {detail.attempts && detail.attempts.length > 1 && (
                            <div className="shrink-0 rounded-2xl border border-border bg-muted/30 overflow-hidden">
                                <div className="flex items-center gap-2 px-4 py-2.5 border-b border-border bg-muted/50">
                                    <RotateCw className="size-4 text-amber-500" />
                                    {/* 标题与计数取 log.card 的键: tLog 所在的 channelAttempts 命名空间只有状态类文案,
                                        查 retryDetails / attemptCount 会落到键路径上(此前详情弹窗即如此)。 */}
                                    <span className="text-sm font-medium">{t('retryDetails')}</span>
                                    <Badge variant="outline" className="text-xs">{t('attempts', { count: detail.attempts.length })}</Badge>
                                </div>
                                <div className="divide-y divide-border max-h-[200px] overflow-auto">
                                    {detail.attempts.map((a, i) => (
                                        <div key={i} className="flex items-center gap-2 px-4 py-2 text-xs">
                                            {a.status === 'success' ? (
                                                <CheckCircle2 className="size-3.5 shrink-0 text-emerald-500" />
                                            ) : (
                                                <XCircle className="size-3.5 shrink-0 text-destructive" />
                                            )}
                                            <span className="font-medium shrink-0">{a.channel_name}</span>
                                            {a.channel_key_remark && a.channel_key_remark !== 'default' && (
                                                <span className="text-muted-foreground shrink-0">· {a.channel_key_remark}</span>
                                            )}
                                            <span className="text-muted-foreground shrink-0">{a.duration}ms</span>
                                            {a.msg && (
                                                <span className="text-destructive/80 truncate min-w-0 flex-1" title={a.msg}>{a.msg}</span>
                                            )}
                                        </div>
                                    ))}
                                </div>
                            </div>
                        )}

                        {/* 调试信息折叠 */}
                        {detail.debug_content && (
                            <div className="flex flex-col shrink-0 rounded-2xl border border-border bg-muted/30 overflow-hidden max-h-[200px]">
                                <button
                                    type="button"
                                    onClick={() => setDebugExpanded((v) => !v)}
                                    className="flex items-center gap-2 px-4 py-2.5 border-b border-border bg-muted/50 w-full text-left cursor-pointer select-none hover:bg-muted/70 transition-colors shrink-0"
                                >
                                    <AlertCircle className="size-4 text-amber-500" />
                                    <span className="text-sm font-medium">{tLog('debugInfo')}</span>
                                    <ChevronDown className={cn('size-4 ml-auto text-muted-foreground transition-transform duration-200', debugExpanded && 'rotate-180')} />
                                </button>
                                <AnimatePresence initial={false}>
                                    {debugExpanded && (
                                        <motion.div
                                            initial={{ height: 0, opacity: 0 }}
                                            animate={{ height: 'auto', opacity: 1 }}
                                            exit={{ height: 0, opacity: 0 }}
                                            transition={{ duration: 0.2, ease: 'easeInOut' }}
                                            className="overflow-auto"
                                        >
                                            <FullContentBody content={detail.debug_content} className="p-3 overflow-auto h-full" />
                                        </motion.div>
                                    )}
                                </AnimatePresence>
                            </div>
                        )}
                    </div>
                )}
            </DialogContent>
        </DialogRoot>
    );
}
