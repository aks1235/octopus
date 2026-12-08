import { useTranslations } from 'use-intl';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import type { ChannelFormState } from './state';

// selectClassName 与项目里的 Input 保持同一外形; 项目尚未封装 Select, 原生控件套同一套边框与焦点环。
const selectClassName = 'h-9 w-full rounded-xl border border-border bg-background px-3 text-sm focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring';

/**
 * FormPlanQuota 配置订阅套餐额度的采集。
 *
 * 两种厂商的凭证形态不同, 表单因此分叉:
 * - 火山方舟: 用量在云控制面上, 只认账号级 AK/SK, 渠道里那把推理 key 调过去会被上游拒绝;
 * - OpenCode Go: 额度接口与推理共用同一把 key, 后端直接取渠道的第一条启用凭据, 无需再填。
 * - DeepSeek: 采的是账户余额(按量计费没有订阅窗口), 同样用渠道里的推理 key, 无需再填。
 * 留空厂商即整组关闭, 不采集也不占面板。
 */
export function FormPlanQuota({ state, setState, idPrefix }: {
    state: ChannelFormState;
    setState: (next: ChannelFormState) => void;
    idPrefix: string;
}) {
    const t = useTranslations('channel.form.planQuota');
    // 只有火山需要套餐类型与账号级 AK/SK: 其余两家都只认渠道里的推理 key。
    const needsCredentials = state.plan_quota_vendor === 'volcengine';
    const vendorHint = state.plan_quota_vendor === 'opencode'
        ? t('opencodeHint')
        : state.plan_quota_vendor === 'deepseek'
            ? t('deepseekHint')
            : t('vendorHint');

    return (
        <div className="space-y-4 pt-2">
            <div className="space-y-2">
                <Label htmlFor={`${idPrefix}-plan-vendor`}>{t('vendor')}</Label>
                <select
                    id={`${idPrefix}-plan-vendor`}
                    value={state.plan_quota_vendor}
                    onChange={(e) => setState({
                        ...state,
                        plan_quota_vendor: e.target.value,
                        // 火山需要套餐类型, 选中时补默认值; 其它厂商与关闭状态一律清空, 免得留一份无主的 kind。
                        plan_quota_kind: e.target.value === 'volcengine' ? (state.plan_quota_kind || 'agent_plan') : '',
                    })}
                    className={selectClassName}
                >
                    <option value="">{t('vendorNone')}</option>
                    <option value="volcengine">{t('vendorVolcengine')}</option>
                    <option value="opencode">{t('vendorOpencode')}</option>
                    <option value="deepseek">{t('vendorDeepseek')}</option>
                </select>
                <p className="text-xs text-muted-foreground">
                    {vendorHint}
                </p>
            </div>

            {needsCredentials && (
                <>
                    <div className="space-y-2">
                        <Label htmlFor={`${idPrefix}-plan-kind`}>{t('kind')}</Label>
                        <select
                            id={`${idPrefix}-plan-kind`}
                            value={state.plan_quota_kind}
                            onChange={(e) => setState({ ...state, plan_quota_kind: e.target.value })}
                            className={selectClassName}
                        >
                            <option value="agent_plan">{t('kindAgentPlan')}</option>
                            {/* Coding Plan 走另一个 Action 与另一套字段, 后端尚未接入, 先置灰避免选了没反应。 */}
                            <option value="coding_plan" disabled>{t('kindCodingPlan')}</option>
                        </select>
                    </div>

                    <div className="space-y-2">
                        <Label htmlFor={`${idPrefix}-plan-ak`}>{t('accessKeyId')}</Label>
                        <Input
                            id={`${idPrefix}-plan-ak`}
                            value={state.plan_quota_access_key_id}
                            onChange={(e) => setState({ ...state, plan_quota_access_key_id: e.target.value })}
                            className="rounded-xl"
                            autoComplete="off"
                            spellCheck={false}
                        />
                    </div>

                    <div className="space-y-2">
                        <Label htmlFor={`${idPrefix}-plan-sk`}>{t('secretAccessKey')}</Label>
                        <Input
                            id={`${idPrefix}-plan-sk`}
                            type="password"
                            value={state.plan_quota_secret_access_key}
                            onChange={(e) => setState({ ...state, plan_quota_secret_access_key: e.target.value })}
                            className="rounded-xl"
                            autoComplete="new-password"
                            placeholder={state.plan_secret_configured ? t('secretKeep') : ''}
                        />
                        <p className="text-xs text-muted-foreground">{t('secretHint')}</p>
                    </div>
                </>
            )}
        </div>
    );
}
