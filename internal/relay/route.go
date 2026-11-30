package relay

import (
	"maps"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
)

// RouteState 是一个分组的进程内路由状态; 跨该分组的全部请求共享。
// 同时作为路由流的消息形状与分组读取响应中的 runtime 字段: 冷却, 探测与亲和都是本包路由算法的概念,
// 故状态形状由本包定义, 分组的持久化配置不含它; 内部标志未导出, 不会随消息出到 JSON。
// 两种模式共用 CurrentItemID: 手动模式下即人工指定的成员, 故障转移模式下由路由决定,
// 前端由此只读这一个字段即可知道当前承载请求的成员, 无需再按模式分支。
type RouteState struct {
	GroupID       int           `json:"group_id"`        // 状态所属的分组 ID, 供状态流按分组定位。
	CurrentItemID int           `json:"current_item_id"` // 当前承载请求的成员 ID, 0 表示尚未建立路由或未人工指定。
	ProbeItemID   int           `json:"probe_item_id"`   // 当前占用恢复探测的成员 ID, 同一分组同时只允许一个成员被探测; 手动模式恒为 0。
	AffinityUntil int64         `json:"affinity_until"`  // 当前路由的亲和截止 Unix 毫秒时间, 0 表示无亲和; 手动模式恒为 0。
	Cooldowns     map[int]int64 `json:"cooldowns"`       // 失败成员 ID 对应的冷却截止 Unix 毫秒时间, 已到期的条目由前端按当前时间忽略。

	affinityArmed bool // 当前路由下一次成功后是否开始亲和, 仅故障切换后为真。

	trips map[int]int // 成员 ID 对应的连续冷却次数, 决定指数退避档位; 未导出故不出 JSON, 与 Cooldowns 同生命周期。
}

// cooldownMaxShift 是指数退避的移位上限, 防止连续冷却次数过大时移位溢出; 实际时长仍由封顶值兜底。
const cooldownMaxShift = 20

// cooldownSeconds 返回成员第 trips 次连续冷却的时长: base 起按 2 倍递增, 封顶 max。
// 成功一次后 trips 清零, 下次回到 base。移位上限与封顶双重保护, 不做可能溢出的移位。
func cooldownSeconds(base, max, trips int) int {
	if base < 1 {
		base = 1
	}
	if max < base {
		max = base
	}
	shift := trips - 1
	if shift < 0 {
		shift = 0
	}
	if shift > cooldownMaxShift {
		shift = cooldownMaxShift
	}
	// base<<shift 会超过封顶时直接取上限, 同时避免移位溢出(int 为有符号)。
	if base > max>>uint(shift) {
		return max
	}
	return base << shift
}

const routeStreamBuffer = 16 // 单个路由流连接的非阻塞消息缓冲容量。

var (
	routeMu      sync.Mutex                           // routeMu 保护全部分组路由状态。
	routes       = make(map[int]*RouteState)          // routes 按分组 ID 保存路由状态。
	routeStreams = make(map[chan RouteState]struct{}) // 全部路由 SSE 连接。
)

// routeWalk 是单个转发请求内的选路游标: 记录本轮"走到哪个成员", 决定下一次从哪继续。
// 游标只在本请求内存活; 跨请求的亲和/冷却/探测仍在 RouteState。
// 请求内游标只向下走: 成员失败后从它的下一位继续而非回到队头重扫, 走完一圈才绕回头部,
// 高优先级成员中途恢复也不插队, 等游标绕回时自然轮到; 成员多冷却短时不会反复回头撞刚失败的渠道。
type routeWalk struct {
	lastItemID int // 最近一次选中并尝试的成员; 0 表示尚未开始。
}

// roundRobinCounters 是轮询模式的 per-group 原子计数器, 每个请求起步时递增一次决定旋转起点。
var roundRobinCounters sync.Map // map[int]*uint64, 按分组 ID 隔离。

// RouteStateOf 返回分组当前的实时路由状态, 供读取接口随分组一并返回。
// 手动模式没有进程内路由: 当前成员即人工指定的成员, 冷却与亲和均不适用, 故直接由分组配置得出。
func RouteStateOf(group model.Group) RouteState {
	if group.Mode == model.GroupModeManual {
		return RouteState{
			GroupID:       group.ID,
			CurrentItemID: group.ActiveItemID,
			Cooldowns:     map[int]int64{},
		}
	}

	routeMu.Lock()
	defer routeMu.Unlock()

	route := routes[group.ID]
	if route == nil {
		return RouteState{GroupID: group.ID, Cooldowns: map[int]int64{}}
	}
	state := *route
	state.Cooldowns = maps.Clone(route.Cooldowns)
	return state
}

// ResetRouteState 丢弃分组的进程内路由状态, 用于分组切换选择模式或被删除。
// 不丢弃的话冷却与亲和会在 failover 切到 manual 再切回来之后复活并继续影响选路, 分组删除后其状态也会永久残留。
// 轮询计数器一并丢弃: 路由状态是它的语义归属, 分组重建后从队头重新轮起。
func ResetRouteState(groupID int) {
	routeMu.Lock()
	defer routeMu.Unlock()

	delete(routes, groupID)
	roundRobinCounters.Delete(groupID)
}

// ClearGroupCooldowns 清空分组的全部成员冷却与连续冷却计数并释放探测占用, 供人工重置入口使用。
// 与 ResetRouteState 的差异: 只恢复候选资格, 当前路由/亲和/轮询计数全部保留 ——
// 重置语义是"让冷却成员重新可选", 不是"路由从头再来"。
func ClearGroupCooldowns(groupID int) {
	routeMu.Lock()
	defer routeMu.Unlock()

	route := routes[groupID]
	if route == nil {
		return
	}
	if len(route.Cooldowns) == 0 && route.ProbeItemID == 0 {
		return
	}
	route.Cooldowns = make(map[int]int64)
	route.trips = make(map[int]int)
	route.ProbeItemID = 0
	publishRouteLocked(route)
}

// clearMemberCooldown 清除单个成员的冷却与连续计数并释放其探测占用, 供分组成员测试成功后调用,
// 返回清之前该成员是否在冷却中。与 recordRouteSuccess 的探测分支相比刻意少了"立即切回":
// 测试是旁路观测, 清掉冷却后扫描自然轮到该成员, 不因测试行为强制切换正在进行的流量。
func clearMemberCooldown(groupID, itemID int) bool {
	routeMu.Lock()
	defer routeMu.Unlock()

	route := routes[groupID]
	if route == nil {
		return false
	}
	_, cooling := route.Cooldowns[itemID]
	probeHeld := route.ProbeItemID == itemID
	delete(route.Cooldowns, itemID)
	delete(route.trips, itemID)
	if probeHeld {
		route.ProbeItemID = 0
	}
	if cooling || probeHeld {
		publishRouteLocked(route)
	}
	return cooling
}

// pickGroupItem 按分组模式选择本轮目标成员, 没有可用成员时返回零值; group.Items 已按 Priority 升序排列。
// walk 是本请求的游标: 选中后调用方把成员 ID 写回 walk, 下一轮由此继续(粘住重试或向下切换)。
// 选路前先剔除不可选成员: 渠道或凭据被禁用以及授权两侧缺失与冷却同级, 直接不进入选路,
// 不产生失败计数, 不占用恢复探测名额; 禁用不等于删除, 成员仍在分组里, 界面以 Available 标记不可用。
func pickGroupItem(group model.Group, walk *routeWalk, want model.Protocol) model.GroupItem {
	if group.Mode == model.GroupModeManual {
		// 手动模式只认人工指定的那一个成员, 因此**不受探测熔断影响**: 熔断的目的是省掉"先撞一次再换下一个"
		// 的浪费, 而这里没有"下一个", 跳过它只会让请求在等待循环里挂到客户端超时。
		// 结论可能是假阴性(探测打的是 1+1, 真实请求可能通), 人工钉住就按人工的意思试一次。
		for _, item := range usableGroupItems(group, want) {
			if item.ID == group.ActiveItemID {
				return item
			}
		}
		return model.GroupItem{}
	}
	items := selectableGroupItems(group, want)
	if len(items) == 0 {
		return model.GroupItem{}
	}
	// 故障转移按近期失败率重排: 不稳定的成员沉到后面, 不必每次都从队头撞它一遍。
	// 轮询不排 —— 它本来就均匀轮到每个成员, 排序只改一轮内的次序, 降不了被点到的次数。
	if group.Mode == model.GroupModeFailover {
		items = orderByOutcome(items)
	}

	routeMu.Lock()
	defer routeMu.Unlock()

	route := groupRouteLocked(group)
	now := time.Now().UnixMilli()
	if route.AffinityUntil <= now {
		route.AffinityUntil = 0
	}

	// 粘住当前: 同一请求内上一轮选中的成员仍可选且未进冷却时继续用它, 这就是"同一成员重试";
	// 已进冷却说明该成员的尝试次数耗尽, 游标从它的下一位继续。
	if walk.lastItemID != 0 {
		if last := itemOf(items, walk.lastItemID); last.ID != 0 {
			if deadline, cooling := route.Cooldowns[last.ID]; !cooling || deadline <= now {
				return last
			}
		}
	}

	// 确定扫描起点: 有游标基准时从基准的下一位开始(到尾绕回头部); 基准消失(成员被删或禁用)或尚未开始时按模式定起点。
	// 用 ID 定位而非下标: 分组每轮重读, 成员集合可能增删, ID 稳定而"基准之后的第一个"在集合变化后仍然语义正确。
	start := 0
	if walk.lastItemID != 0 {
		if base := indexOfItem(items, walk.lastItemID); base >= 0 {
			start = base + 1
		} else {
			start = routeStartIndex(group, route, items, now)
		}
	} else {
		start = routeStartIndex(group, route, items, now)
	}
	return scanGroupItems(items, route, now, start)
}

// routeStartIndex 在游标没有基准时按模式给出起步位置。
// 故障转移: 亲和期内从当前成员起步(跨请求亲和), 亲和期内当前成员已不可选(如渠道被禁用)则亲和立即失效回队头。
// 轮询: per-group 计数器旋转起步位, 每个请求轮到下一名成员; 旋转是轮询的存在意义, 不参与亲和。
func routeStartIndex(group model.Group, route *RouteState, items []model.GroupItem, now int64) int {
	if group.Mode == model.GroupModeRoundRobin {
		counter, _ := roundRobinCounters.LoadOrStore(group.ID, new(uint64))
		return int((atomic.AddUint64(counter.(*uint64), 1) - 1) % uint64(len(items)))
	}

	// 亲和期内当前成员已不可选(如渠道被禁用)时亲和立即失效, 重新选路。
	if route.CurrentItemID != 0 && route.AffinityUntil > now {
		if base := indexOfItem(items, route.CurrentItemID); base >= 0 {
			return base
		}
		route.CurrentItemID = 0
		route.AffinityUntil = 0
		publishRouteLocked(route)
	}
	return 0
}

// scanGroupItems 从 start 起按优先级环形扫描一周, 返回第一个通过冷却与探测门控的成员;
// 全员被门控挡下时返回零值, 调用方按既有重试间隔等待后重扫, 不新增上限与报错终态。
// 冷却只做闸门: 冷却中的成员直接跳过继续向下; 冷却已到期的成员只放行一个探测请求, 避免全部请求同时涌向尚未恢复的成员。
func scanGroupItems(items []model.GroupItem, route *RouteState, now int64, start int) model.GroupItem {
	for i := 0; i < len(items); i++ {
		item := items[(start+i)%len(items)]
		deadline, cooling := route.Cooldowns[item.ID]
		if cooling && deadline > now {
			continue
		}
		if cooling {
			if route.ProbeItemID != 0 {
				continue
			}
			route.ProbeItemID = item.ID
			publishRouteLocked(route)
			return item
		}
		route.CurrentItemID = item.ID
		publishRouteLocked(route)
		return item
	}
	return model.GroupItem{}
}

// usableGroupItems 返回分组内"能转发"的成员, 保持原有优先级顺序。
// 口径与界面 Available 一致: ChannelGrantGet 能取得授权, 即渠道与凭据均启用且授权两侧均在。
// 与 selectableGroupItems 的区别只有一条: 这里不看探测熔断。
func usableGroupItems(group model.Group, want model.Protocol) []model.GroupItem {
	items := make([]model.GroupItem, 0, len(group.Items))
	for _, item := range group.Items {
		grant, err := op.ChannelGrantGet(item.ChannelGrantID)
		if err != nil || !grantServesProtocol(grant.Protocols, want) {
			continue
		}
		items = append(items, item)
	}
	return items
}

// grantServesProtocol 判断授权能否承接客户端使用的协议。
// System One 只能同协议直通(对话消息造不出 state/questions), 授权没有该位就直接服务不了;
// 三种对话协议之间可由转换器互转, 授权只要落了任一位就能承接本轮请求。
// want 为 0 表示不按协议过滤(界面按"能参与选路"编号时没有请求上下文);
// 协议位为空视为信息不足(旧数据或构造出来的实体), 放行交给 buildOutbound 给出具体错误。
func grantServesProtocol(protocols, want model.Protocol) bool {
	if protocols == 0 || want == 0 {
		return true
	}
	if want == model.ProtocolTypeSafeSystemOne {
		return protocols&model.ProtocolTypeSafeSystemOne != 0
	}
	return protocols&(model.ProtocolOpenAIChatCompletion|model.ProtocolOpenAIResponse|model.ProtocolAnthropicMessage) != 0
}

// selectableGroupItems 返回分组内当前可选路的成员, 保持原有优先级顺序。
// 在"能转发"之上再剔除"已判死且结论未过期"的成员(探测熔断): 它们要么确定性失败、要么连续抖动,
// 每轮都先撞一次只会白等一个超时。转发每轮重读分组后调用, 只查内存缓存, 不引入新的缓存副本。
func selectableGroupItems(group model.Group, want model.Protocol) []model.GroupItem {
	now := time.Now().Unix()
	usable := usableGroupItems(group, want)
	selectable := make([]model.GroupItem, 0, len(usable))
	for _, item := range usable {
		// usable 已证明授权可取, 这里的 err 只是同轮内的变更, 按不可选处理。
		grant, err := op.ChannelGrantGet(item.ChannelGrantID)
		if err != nil || op.GrantProbeDead(grant, now) {
			continue
		}
		selectable = append(selectable, item)
	}
	// 全员被判死时退回"可用但未过滤"的集合: 宁可白试一次, 也不让整组变成零成员而卡在等待循环里。
	// 探测结论可能整体陈旧(例如整段时间网络不通), 这条兜底保证熔断不会升级成"分组不可用"。
	if len(selectable) == 0 {
		return usable
	}
	return selectable
}

// recordRouteSuccess 上报一轮成功: 结束该成员的冷却与探测占用, 并在故障切换后按配置开始亲和。
func recordRouteSuccess(group model.Group, itemID int) {
	if group.Mode == model.GroupModeManual {
		return
	}

	routeMu.Lock()
	defer routeMu.Unlock()

	route := routes[group.ID]
	if route == nil {
		return
	}
	now := time.Now().UnixMilli()
	changed := false

	// 成功一次即清零该成员的连续冷却次数, 下次失败回到基础冷却时长; trips 不出 JSON, 无需单独发布。
	delete(route.trips, itemID)

	// 探测成功说明该成员已恢复, 解除冷却; 若当前路由不在亲和期内则立即切回该成员。
	if route.ProbeItemID == itemID {
		route.ProbeItemID = 0
		delete(route.Cooldowns, itemID)
		if route.CurrentItemID == 0 || route.AffinityUntil <= now {
			route.CurrentItemID = itemID
			route.AffinityUntil = 0
		}
		changed = true
	}
	// 亲和只在故障切换后的首次成功时开始, 使请求在一段时间内稳定留在备用成员上。
	if route.CurrentItemID == itemID && route.affinityArmed {
		route.affinityArmed = false
		if group.RelayConfig.MemberAffinitySeconds > 0 {
			route.AffinityUntil = now + int64(group.RelayConfig.MemberAffinitySeconds)*1000
			changed = true
		}
	}
	if changed {
		publishRouteLocked(route)
	}
}

// recordRouteFailure 上报一轮失败: 达到配置的总尝试次数后将该成员打入冷却并让出当前路由, 返回是否已冷却。
// failures 为该成员在本请求内包含首次请求的连续失败次数, 由调用方累计。
func recordRouteFailure(group model.Group, itemID, failures int) bool {
	if group.Mode == model.GroupModeManual {
		return false
	}

	routeMu.Lock()
	defer routeMu.Unlock()

	route := routes[group.ID]
	if route == nil {
		return false
	}
	// 探测请求只有一次机会, 常规成员达到配置的总尝试次数后进入冷却。
	if route.ProbeItemID != itemID && failures < group.RelayConfig.MemberMaxAttempts {
		return false
	}

	now := time.Now().UnixMilli()
	// 连续冷却按指数退避升级: 第 N 次触发时长 = min(base × 2^(N-1), 上限); 成功一次由 recordRouteSuccess 清零。
	if route.trips == nil {
		route.trips = make(map[int]int)
	}
	route.trips[itemID]++
	trips := route.trips[itemID]
	cooldown := cooldownSeconds(group.RelayConfig.MemberCooldownSeconds, group.RelayConfig.MemberMaxCooldownSeconds, trips)
	route.Cooldowns[itemID] = now + int64(cooldown)*1000
	if route.ProbeItemID == itemID {
		route.ProbeItemID = 0
	}
	// 当前路由失败才需要下一个成员开始亲和; 独立探测失败不影响当前路由。
	// 亲和只在故障转移模式下武装: 轮询按计数器旋转起步, 不参与亲和, 失败切换后不得留下亲和窗口。
	if route.CurrentItemID == itemID {
		route.CurrentItemID = 0
		route.AffinityUntil = 0
		if group.Mode == model.GroupModeFailover {
			route.affinityArmed = true
		}
	}
	publishRouteLocked(route)
	return true
}

// releaseRouteProbe 归还未产生成败结论的探测占用, 用于请求被人工中止或客户端断开。
func releaseRouteProbe(group model.Group, itemID int) {
	routeMu.Lock()
	defer routeMu.Unlock()

	if route := routes[group.ID]; route != nil && route.ProbeItemID == itemID {
		route.ProbeItemID = 0
		publishRouteLocked(route)
	}
}

// groupRouteLocked 取出分组路由状态并清理已删除成员的残留; 调用方必须持有锁。
func groupRouteLocked(group model.Group) *RouteState {
	route := routes[group.ID]
	if route == nil {
		route = &RouteState{GroupID: group.ID, Cooldowns: make(map[int]int64), trips: make(map[int]int)}
		routes[group.ID] = route
	}
	items := make(map[int]bool, len(group.Items))
	for _, item := range group.Items {
		items[item.ID] = true
	}
	for itemID := range route.Cooldowns {
		if !items[itemID] {
			delete(route.Cooldowns, itemID)
		}
	}
	// 已删除成员的连续冷却次数一并清理, 与冷却同生命周期, 不留残留计数。
	for itemID := range route.trips {
		if !items[itemID] {
			delete(route.trips, itemID)
		}
	}
	if route.ProbeItemID != 0 && !items[route.ProbeItemID] {
		route.ProbeItemID = 0
	}
	if route.CurrentItemID != 0 && !items[route.CurrentItemID] {
		route.CurrentItemID = 0
		route.AffinityUntil = 0
		route.affinityArmed = false
	}
	return route
}

// itemOf 返回成员列表内指定 ID 的成员, 不存在时返回零值。
func itemOf(items []model.GroupItem, itemID int) model.GroupItem {
	for _, item := range items {
		if item.ID == itemID {
			return item
		}
	}
	return model.GroupItem{}
}

// indexOfItem 返回成员在列表内的位置, 不存在时返回 -1。
func indexOfItem(items []model.GroupItem, itemID int) int {
	for i, item := range items {
		if item.ID == itemID {
			return i
		}
	}
	return -1
}

// publishRouteLocked 非阻塞发布路由状态, 连接拥塞时关闭它并交给客户端重连获取全量快照; 冷却表按值复制以免前端读到后续变更; 调用方必须持有锁。
func publishRouteLocked(route *RouteState) {
	message := *route
	message.Cooldowns = maps.Clone(route.Cooldowns)
	for stream := range routeStreams {
		select {
		case stream <- message:
		default:
			delete(routeStreams, stream)
			close(stream)
		}
	}
}

// OpenRouteStream 注册路由流连接, 返回后续增量通道。
// 不再返回快照: 分组读取接口已随分组带回当前路由状态, 前端由此拿到的初始值即全量, 连接只负责增量。
func OpenRouteStream() chan RouteState {
	routeMu.Lock()
	defer routeMu.Unlock()

	stream := make(chan RouteState, routeStreamBuffer)
	routeStreams[stream] = struct{}{}
	return stream
}

// CloseRouteStream 注销并关闭指定路由流连接。
func CloseRouteStream(stream chan RouteState) {
	routeMu.Lock()
	defer routeMu.Unlock()

	if _, exists := routeStreams[stream]; exists {
		delete(routeStreams, stream)
		close(stream)
	}
}
