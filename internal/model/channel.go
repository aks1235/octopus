package model

// 渠道支持的上游线协议, 以位掩码存储, 一条渠道授权可同时支持多个协议。
type Protocol uint8

// 协议位从 1 << 1 开始, 1 << 0 保留待用; 位值会落库并与前端交互, 不可再变更。
const (
	ProtocolOpenAIChatCompletion Protocol = 1 << 1 // OpenAI Chat Completions 协议。
	ProtocolOpenAIResponse       Protocol = 1 << 2 // OpenAI Responses 协议。
	ProtocolAnthropicMessage     Protocol = 1 << 3 // Anthropic Messages 协议。
	// ProtocolTypeSafeSystemOne 是 TypeSafe System One 决策协议: 请求体为 state 与 questions, 响应体为
	// answers, 既无流式也无模型列表, 且与对话协议无法互转(对话消息里没有决策体), 只能同协议直通。
	ProtocolTypeSafeSystemOne Protocol = 1 << 4
)

// 上游在标准协议之上的方言。
// 同一协议下不同服务商仍可能有请求体或响应体上的差异, 例如思考内容放 reasoning_content 还是 reasoning,
// 这类差异无法由地址与路径表达, 需按方言分支构造出站转换器。
// 地址与路径不属于方言范畴, 由前端按服务商预填到渠道字段上。
type Dialect string

const (
	DialectGeneric Dialect = "generic" // 标准协议, 不做任何厂商特化。
)

// 渠道的可编辑配置; 落库时平铺成 channels 的各列, 出入 JSON 时平铺成渠道读写接口的各字段。
// 单独成结构体是为了让库内实体, 读取副本与提交请求共用同一份定义: 这些字段在三处的形状本就一致,
// 各写一遍只会让加字段时漏改其中一处。
// 不带 binding 约束: 保存与探测都收这一份配置, 但两者的必填项不同 —— 探测发生在渠道尚未命名时,
// 故必填校验分别由 normalizeChannelConfig 与 fetchUpstreamModels 按各自的需要给出。
type ChannelConfig struct {
	Name                     string         `json:"name" gorm:"unique;not null"`                                                                        // 渠道名称。
	Dialect                  Dialect        `json:"dialect" gorm:"not null;default:generic"`                                                            // 上游方言, 决定出站转换器的厂商特化配置。
	Enabled                  bool           `json:"enabled" gorm:"default:true"`                                                                        // 渠道是否可用。
	BaseURL                  string         `json:"base_url"`                                                                                           // 上游默认地址, 各协议共用。
	OpenAIBaseURL            string         `json:"openai_base_url" gorm:"column:openai_base_url"`                                                      // OpenAI 侧专用地址; 留空沿用 BaseURL。
	AnthropicBaseURL         string         `json:"anthropic_base_url" gorm:"column:anthropic_base_url"`                                                // Anthropic 侧专用地址; 留空沿用 BaseURL。
	OpenAIChatCompletionPath string         `json:"openai_chat_completion_path" gorm:"column:openai_chat_completion_path;default:/v1/chat/completions"` // OpenAI Chat Completions 请求路径; 留空由后端填默认路径。
	OpenAIResponsePath       string         `json:"openai_response_path" gorm:"column:openai_response_path;default:/v1/responses"`                      // OpenAI Responses 请求路径; 留空由后端填默认路径。
	AnthropicMessagePath     string         `json:"anthropic_message_path" gorm:"column:anthropic_message_path;default:/v1/messages"`                   // Anthropic Messages 请求路径; 留空由后端填默认路径。
	// TypeSafeSystemOnePath 是 System One 决策请求路径。留空表示用库默认的 /systemone(地址侧按 v1 归一);
	// 填了就按"地址 + 该路径"原样拼接, 此时地址不再自动补 /v1, 上游把决策端点挂在别处时用(如 /v1/decisions)。
	TypeSafeSystemOnePath string `json:"typesafe_systemone_path" gorm:"column:typesafe_systemone_path;default:''"`
	Proxy                    bool           `json:"proxy" gorm:"default:false"`                                                                         // 是否使用代理。
	ChannelProxy             string         `json:"channel_proxy"`                                                                                      // 渠道专用代理地址; 留空表示不用渠道专用代理。
	CustomHeader             []CustomHeader `json:"custom_header" gorm:"serializer:json"`                                                               // 追加到上游请求的 Header。
	ParamOverride            string         `json:"param_override"`                                                                                     // 请求参数覆盖配置; 留空表示不覆盖。
	MatchRegex               string         `json:"match_regex"`                                                                                        // 拉取模型列表时的过滤表达式; 留空表示不过滤。
	HealthCheckSkip          bool           `json:"health_check_skip" gorm:"default:false"`                                                             // 跳过健康检查; 适用于无模型列表接口的渠道(探测必 404 但转发可用)。
	// Official 标记官方直连或云厂商托管的渠道(按量计费, 或消耗免费试用额度)。
	// 只影响定时探测的节奏: 这些渠道每探一次都在动真实额度, 故不进 6-12 小时的常规轮,
	// 改由每日夜间单独一轮负责(见 internal/task/probe_official.go)。选路与转发不受影响。
	Official bool `json:"official" gorm:"default:false"`
	// 套餐额度采集配置。订阅制套餐(Coding Plan / Token Plan 一类)的真实余量只在云厂商控制面上,
	// 推理 key 调不通, 必须用账号级 AK/SK 签名另发一路请求; 留空则本渠道不采集额度。
	PlanQuotaVendor          string `json:"plan_quota_vendor" gorm:"default:''"`                                                // 采集厂商: volcengine / opencode。
	PlanQuotaKind            string `json:"plan_quota_kind" gorm:"default:''"`                                                  // 套餐类型: agent_plan / coding_plan。
	PlanQuotaAccessKeyID     string `json:"plan_quota_access_key_id" gorm:"column:plan_quota_access_key_id;default:''"`         // 云账号 AccessKey ID。
	PlanQuotaSecretAccessKey string `json:"plan_quota_secret_access_key" gorm:"column:plan_quota_secret_access_key;default:''"` // 云账号 SecretAccessKey; 读取不回传。
}

// BaseURLFor 返回指定协议应使用的上游地址。
//
// 有些平台同一家却按协议分了入口: 火山方舟 Agent Plan 的 OpenAI 是 /api/plan/v3、Anthropic 是 /api/plan;
// 阿里云 Token Plan 的 OpenAI 是 /compatible-mode/v1、Anthropic 是 /apps/anthropic。只有一个 BaseURL 时
// 只能拆成两条渠道, 模型与授权各维护一份。专用地址留空即沿用默认地址, 老渠道行为完全不变。
func (c ChannelConfig) BaseURLFor(protocol Protocol) string {
	if protocol == ProtocolAnthropicMessage {
		if c.AnthropicBaseURL != "" {
			return c.AnthropicBaseURL
		}
		return c.BaseURL
	}
	// System One 只有单一入口, 不区分 OpenAI 与 Anthropic 专用地址, 直接用基础地址。
	if protocol == ProtocolTypeSafeSystemOne {
		return c.BaseURL
	}
	if c.OpenAIBaseURL != "" {
		return c.OpenAIBaseURL
	}
	return c.BaseURL
}

// 单个上游渠道的共享配置; 路径按协议分别配置, 凭据由 ChannelKey 提供。
type Channel struct {
	ID            int            `json:"id" gorm:"primaryKey"` // 渠道主键。
	ChannelConfig                // 可编辑配置, 平铺为 channels 的各列。
	Keys          []ChannelKey   `json:"-" gorm:"foreignKey:ChannelID;constraint:OnDelete:CASCADE"` // 渠道下的上游凭据; 不出 JSON, 读取走 ChannelDetail。
	Models        []ChannelModel `json:"-" gorm:"foreignKey:ChannelID;constraint:OnDelete:CASCADE"` // 渠道提供的模型; 不出 JSON, 读取走 ChannelDetail。
	StatsMetrics                 // 渠道自身的累计统计。

	// 健康状态列不在 ChannelConfig: 它们由健康检查任务维护而非用户编辑, 表单无从给出;
	// 不出 JSON: 编辑形态不携带只读状态, 读取侧统一走 ChannelStats 的同名字段。
	HealthFailCount int    `json:"-" gorm:"not null;default:0"`  // 连续健康检查失败次数; 探测成功后清零。
	LastHealthError string `json:"-" gorm:"not null;default:''"` // 最近一次健康检查的失败原因; 探测成功后清空。
	LastHealthAt    int64  `json:"-" gorm:"not null;default:0"`  // 最近一次健康检查完成的 unix 秒; 0 表示尚未检查过。
	AutoDisabled    bool   `json:"-" gorm:"not null;default:0"`  // 是否因连续健康检查失败被自动禁用; 人工重新启用时清除。
}

// 渠道凭据的可编辑配置; 名称在渠道内唯一, 整体替换时以它为匹配依据。
// 与 ChannelConfig 同理, 库内实体与读写接口共用这一份定义。
type ChannelKeyConfig struct {
	Name    string `json:"name" gorm:"not null;index:idx_channel_key,unique"` // 凭据名称, 界面展示与人工识别用。
	Key     string `json:"key" gorm:"not null"`                               // 上游访问凭据。
	Enabled bool   `json:"enabled" gorm:"default:true"`                       // 是否可用, 禁用后不参与选路但保留统计。
}

// 渠道下的一份上游凭据; 不同凭据通常对应不同的额度与计费。
type ChannelKey struct {
	ID               int `json:"id" gorm:"primaryKey"`                                    // 凭据主键。
	ChannelID        int `json:"channel_id" gorm:"not null;index:idx_channel_key,unique"` // 所属渠道 ID。
	ChannelKeyConfig     // 可编辑配置, 平铺为 channel_keys 的各列。
	StatsMetrics         // 该凭据自身的累计统计。
}

// 渠道提供的单个上游模型。
type ChannelModel struct {
	ID           int    `json:"id" gorm:"primaryKey"`                                      // 渠道模型主键。
	ChannelID    int    `json:"channel_id" gorm:"not null;index:idx_channel_model,unique"` // 所属渠道 ID。
	Name         string `json:"name" gorm:"not null;index:idx_channel_model,unique"`       // 上游模型名称。
	StatsMetrics        // 该模型自身的累计统计。
}

// 已下线渠道模型的累计统计归档。
//
// 渠道模型按上游清单的替换语义维护(见 ChannelModelReconcile): 上游不再列出某个模型时,
// channel_models 行连同内嵌的 StatsMetrics 被物理删除, 渠道页的模型统计随之消失; 模型日后
// 重新上线也是一行新记录, 累计从 0 起算。归档表在删除前把这份账接住, 由此两件事成立:
// 已下线模型的历史调用仍能在渠道页看到; 渠道的长期累计不因上游清单变动而丢失。
//
// 键为 (channel_id, name): 同一渠道同名模型反复下线时累加到同一行, 不产生互相覆盖的多条记录。
// 不设外键与级联: 归档是独立账本, 渠道删除时由 ChannelDel 显式清理, 不让配置删除被账本阻塞。
type ChannelModelRetired struct {
	ID           int    `json:"id" gorm:"primaryKey"`
	ChannelID    int    `json:"channel_id" gorm:"not null;uniqueIndex:idx_channel_model_retired"` // 所属渠道 ID。
	Name         string `json:"name" gorm:"not null;uniqueIndex:idx_channel_model_retired"`       // 上游模型名称。
	StatsMetrics        // 该模型下线前的累计统计, 同一模型多次下线时累加。
	RetiredAt    int64  `json:"retired_at" gorm:"not null;default:0"`    // 最近一次下线时间(unix 秒)。
	RetiredTimes int    `json:"retired_times" gorm:"not null;default:0"` // 累计下线次数, 反复上下线的模型由此可辨。
}

// 渠道内的一条上游授权: 指定模型使用指定凭据时支持的协议集合, 也是转发的最小单位。
// 上游按凭据分组授权模型, 且同一凭据下不同模型可能位于不同协议的端点, 故协议归属于模型与凭据的组合。
type ChannelGrant struct {
	ID             int           `json:"id" gorm:"primaryKey"`                                                                               // 授权主键。
	ChannelModelID int           `json:"channel_model_id" gorm:"not null;index:idx_channel_grant,unique"`                                    // 渠道模型 ID。
	ChannelModel   *ChannelModel `json:"channel_model,omitempty" gorm:"foreignKey:ChannelModelID;references:ID;constraint:OnDelete:CASCADE"` // 授权引用的渠道模型。
	ChannelKeyID   int           `json:"channel_key_id" gorm:"not null;index:idx_channel_grant,unique"`                                      // 凭据 ID。
	ChannelKey     *ChannelKey   `json:"channel_key,omitempty" gorm:"foreignKey:ChannelKeyID;references:ID;constraint:OnDelete:CASCADE"`     // 授权引用的凭据。
	Protocols      Protocol      `json:"protocols" gorm:"not null"`                                                                          // 该组合支持的协议位掩码。

	// 探测结论: 由分组成员测试落库, 只用于选路跳过与界面标注, 不参与授权对账, 也不改渠道/凭据的启停。
	// 状态用字符串而非布尔: 空串天然表示"从未探测", 与 gorm default:true 的零值坑无关。
	ProbeStatus    string `json:"probe_status" gorm:"not null;default:''"`    // 空=未探测, ok=最近一次探测通过, dead=已判死。
	ProbeReason    string `json:"probe_reason" gorm:"not null;default:''"`    // 判死或最近一次失败的原因摘要, 已截断。
	ProbeAt        int64  `json:"probe_at" gorm:"not null;default:0"`         // 最近一次真实探测完成的时间(unix 秒), 0 表示从未探测。
	ProbeFailCount int    `json:"probe_fail_count" gorm:"not null;default:0"` // 计数类失败(5xx/超时)的连续次数, 成功即清零。
}

// 渠道读写副本: 编辑表单的完整形状, 读取与提交同构。
// 读写同构使前端无需为提交另建一套类型, 后端也无需按字段比对增量: 表单本就一次给出完整配置。
// 凭据与模型只给界面用得上的字段: 两者在渠道内按名称唯一, 提交时也按名称引用, 主键与统计都无从使用。
// 集合字段恒为数组, 读取侧承诺不为 null。
type ChannelDetail struct {
	ID            int `json:"id"` // 渠道主键; 创建时提交 0, 由数据库分配。
	ChannelConfig     // 渠道自身的可编辑配置。
	// PlanSecretConfigured 是只读回执: 该渠道是否已存过 SecretAccessKey。
	// 云账号 SK 的权限远大于一把推理 key, 故读取接口不回传明文, 编辑时留空即表示沿用原值。
	PlanSecretConfigured bool                 `json:"plan_secret_configured"`
	Keys                 []ChannelKeyConfig   `json:"keys"`   // 渠道下的上游凭据。
	Models               []string             `json:"models"` // 渠道提供的上游模型名称。
	Grants               []ChannelGrantConfig `json:"grants"` // 渠道下的授权。
}

// 渠道授权的可编辑形状, 两侧按名称引用。
// 名称在渠道内唯一, 本就是模型与凭据的匹配依据; 而新增的模型与凭据在同一事务内才分配主键,
// 提交方拿不到, 无法在一次请求里既建模型又给它授权。读写用同一种寻址, 界面无需在主键与名称之间翻译。
type ChannelGrantConfig struct {
	ModelName string   `json:"model_name"` // 渠道模型名称。
	KeyName   string   `json:"key_name"`   // 渠道凭据名称。
	Protocols Protocol `json:"protocols"`  // 该组合支持的协议位掩码。
}

// 渠道及其模型的累计统计, 自带展示所需的名称与启停状态。
// 这一份同时充当渠道列表项: 列表页要展示的名称, 启停与模型个数都在此, 模型个数即 Models 的长度,
// 故不再另给渠道概览接口 —— 列表页与首页榜单共用这一条响应, 整份配置在点开编辑时由 /channel/detail 单独取。
// 名称与渠道配置重复给出是有意的: 消费方由此无需再按主键回查渠道。
type ChannelStats struct {
	ChannelID   int    `json:"channel_id"`   // 渠道主键。
	ChannelName string `json:"channel_name"` // 渠道名称。
	Enabled     bool   `json:"enabled"`      // 渠道是否可用, 供列表页的开关与过滤使用。
	// Official 表示这是官方直连或云厂商托管的渠道: 每次探测都消耗真实额度, 定时探测只在夜间跑一次。
	// 列表页据此打"官方"标记, 让人一眼分清哪些渠道挂了要修、哪些只是公益站抽风。
	Official     bool                `json:"official"`
	Models       []ChannelModelStats `json:"models"` // 该渠道各模型的独立统计, 恒为数组; 长度即渠道的模型个数。
	StatsMetrics                     // 渠道自身的累计统计。

	HealthFailCount int    `json:"health_fail_count"` // 连续健康检查失败次数; 探测成功后清零。
	LastHealthError string `json:"last_health_error"` // 最近一次健康检查的失败原因; 探测成功后清空。
	LastHealthAt    int64  `json:"last_health_at"`    // 最近一次健康检查完成的 unix 秒; 0 表示尚未检查过。
	AutoDisabled    bool   `json:"auto_disabled"`     // 是否因连续健康检查失败被自动禁用; 人工重新启用时清除。
}

// 单个渠道模型的累计统计, 含已下线模型。
type ChannelModelStats struct {
	ModelID   int    `json:"model_id"`   // 渠道模型主键; 已下线行为归档表主键(两表各自自增, 靠 Retired 区分)。
	ModelName string `json:"model_name"` // 上游模型名称。
	// Retired 为真表示该模型已从上游清单移除, 仅保留累计统计, 不再参与选路与分组。
	// 与在线模型混在同一数组里: 两者是同一维度的账, 合并后调用方不必再拼第二份列表。
	Retired   bool  `json:"retired"`
	RetiredAt int64 `json:"retired_at"` // 最近一次下线时间(unix 秒); 在线模型为 0。
	StatsMetrics        // 该模型自身的累计统计。
}

// 单个渠道凭据的累计统计。
// 凭据被禁用只影响选路, 统计照常保留, 故带上启停状态供界面区分展示。
type ChannelKeyStats struct {
	KeyID        int    `json:"key_id"`   // 渠道凭据主键。
	KeyName      string `json:"key_name"` // 凭据名称, 界面展示与人工识别用。
	Enabled      bool   `json:"enabled"`  // 凭据是否可用。
	StatsMetrics        // 该凭据自身的累计统计。
}

// 供分组页选取的一条候选授权, 字段与分组成员的展示字段一一对应。
// 分组页只需按渠道分组列出可选授权并判断可用性, 由此无需再拉整份渠道列表:
// 那里带着统计, 路径, 代理与凭据明文, 与选取成员无关。
type ChannelGrantCandidate struct {
	ID          int      `json:"id"`           // 授权主键, 分组成员按它引用。
	ChannelID   int      `json:"channel_id"`   // 授权所属渠道 ID。
	ChannelName string   `json:"channel_name"` // 授权所属渠道名称。
	ModelName   string   `json:"model_name"`   // 授权引用的上游模型名称。
	KeyName     string   `json:"key_name"`     // 授权引用的凭据名称。
	Protocols   Protocol `json:"protocols"`    // 授权支持的协议位掩码。
	Available   bool     `json:"available"`    // 渠道与凭据均启用且模型, 凭据均存在时为真。
}

// 追加到上游请求的单个 Header。
type CustomHeader struct {
	HeaderKey   string `json:"header_key"`   // Header 名称。
	HeaderValue string `json:"header_value"` // Header 值。
}

// 按凭据拉取上游模型列表的请求; 渠道尚未保存时也可试拉, 故随请求携带拉取所需的渠道配置。
// 直接收整份渠道配置而不另立探测专用形状: 探测发生在编辑表单内, 提交方手上本就是完整配置,
// 且探测用的地址, 路径, 代理与过滤表达式必须与保存后生效的完全一致, 收同一份即可; 探测用不上的字段忽略即可。
// 不指定协议: 一次探测同时试 OpenAI 与 Anthropic 两侧, 协议支持情况由各侧的响应决定。
type ChannelFetchModelRequest struct {
	Channel ChannelConfig `json:"channel"`                // 用于拉取的渠道配置, 提供地址, 路径, 代理与 Header。
	Key     string        `json:"key" binding:"required"` // 拉取使用的上游凭据。
}

// 探测到的单个上游模型及其支持的协议集合。
type ChannelFetchModel struct {
	Name      string   `json:"name"`      // 上游模型名称。
	Protocols Protocol `json:"protocols"` // 由探测结果得出的协议位掩码。
}

// 按凭据对渠道模型发起最小真实请求的连通性测试请求。
// 与 ChannelFetchModelRequest 同理: 渠道尚未保存时也可测试, 故随请求携带测试所需的渠道配置,
// 地址, 路径, 代理与 Header 必须与保存后生效的完全一致; 测试用不上的字段忽略即可。
// 模型清单由调用方给出: 单模型重测给一个, 按凭据整测给渠道已配的全部模型。
type ChannelTestKeyRequest struct {
	ChannelID int                  `json:"channel_id"`             // 渠道主键; 表单渠道尚未保存时为 0, 测试日志照写。
	Channel   ChannelConfig        `json:"channel"`                // 用于测试的渠道配置, 提供地址, 路径, 代理与 Header。
	KeyName   string               `json:"key_name"`               // 测试凭据的名称; 授权协议位查找与测试日志标识共用。
	Key       string               `json:"key" binding:"required"` // 测试使用的上游凭据。
	Models    []string             `json:"models"`                 // 待测模型名称列表, 非空由处理方校验。
	Grants    []ChannelGrantConfig `json:"grants"`                 // 渠道授权清单, 按"模型 x 凭据"取实际协议位。
}

// 单个模型的凭据连通性测试结果。
type ChannelKeyTestResult struct {
	ModelName string   `json:"model_name"` // 测试的模型名称。
	Success   bool     `json:"success"`    // 任一协议取得可解析的 2xx 响应即为成功。
	Protocol  Protocol `json:"protocol"`   // 成功时使用的上游协议位; 失败时为 0。
	Error     string   `json:"error"`      // 失败原因摘要, 已截断; 成功时为空。
}

// 健康检查任务的单个候选渠道: 探测所需的渠道配置与启用凭据, 加判定自动禁用/解禁所需的当前健康状态。
// 候选为启用中或已被自动禁用的渠道, 人工禁用的渠道不在其列; 由此探测成功也不会把人工禁用翻回启用。
// 只在进程内由 op 构建后交给健康检查任务, 不出 JSON。
type ChannelHealthCandidate struct {
	ID              int                // 渠道主键。
	ChannelConfig                      // 探测所需的地址, 路径, 代理与 Header; 其中的 Enabled 供解禁判定使用。
	Keys            []ChannelKeyConfig // 探测使用的凭据, 已剔除禁用凭据。
	HealthFailCount int                // 当前连续健康检查失败次数。
	AutoDisabled    bool               // 是否已被自动禁用; 自动禁用的渠道继续探测以便恢复。
}
