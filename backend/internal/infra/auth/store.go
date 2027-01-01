package auth

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/shenfay/go-ddd-scaffold/internal/app/authentication"
	"github.com/shenfay/go-ddd-scaffold/pkg/constants"
	"github.com/shenfay/go-ddd-scaffold/pkg/logger"
	"github.com/shenfay/go-ddd-scaffold/pkg/utils"
)

// Redis 键布局集中在此，避免键前缀散落到各方法里拼字符串：
//
//	refresh_token:{token}     -> sessionID                凭证 → 会话（撤销即失效）
//	device:{sessionID}        -> DeviceSession JSON      会话明细（TTL = 刷新令牌有效期）
//	session_token:{sessionID} -> token                   反向映射，让“按设备撤销”能删掉凭证
//	user_session:{userID}     -> ZSET(sessionID)         活跃会话索引，score = 建立时间
//
// 会话 ID 与刷新令牌刻意分成两个值：会话 ID 会出现在设备列表这类可读响应里，
// 若它同时就是刷新令牌，被窃取的访问令牌就能换回长期有效的凭证。
//
// 索引用 ZSET 而非 SET：设备列表要按建立时间排序、淘汰也要按顺序，
// SET 拿不到顺序，只能把整份设备数组覆盖写回（并发下会丢更新）。
const (
	sessionKeyPrefix   = "device:"
	sessionTokenPrefix = "session_token:"
)

func deviceKey(sessionID string) string {
	return constants.RedisKeyPrefix + sessionKeyPrefix + sessionID
}

func sessionTokenKey(sessionID string) string {
	return constants.RedisKeyPrefix + sessionTokenPrefix + sessionID
}

func refreshKey(refreshToken string) string {
	return constants.RedisKeyRefreshToken + refreshToken
}

func userIndexKey(userID string) string {
	return constants.RedisKeyUserSession + userID
}

// refreshTokenBytes 刷新令牌的随机字节数；128 位以上熵才能抵御枚举
const refreshTokenBytes = 32

// newRefreshToken 生成不透明刷新令牌。
//
// 不用 ULID：ULID 含时间前缀，可预测性虽不足以被伪造，但凭证应当是纯随机比特，
// 而且它的长度不必可读，越短越难看出规律。
func newRefreshToken() (string, error) {
	buf := make([]byte, refreshTokenBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate refresh token: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// sessionStore 设备会话与令牌的存储契约。
//
// 它把“一个会话需要哪几把键”这件事完全封在实现里，上层只表达业务动作，
// 将来换存储介质（如落库以支持跨集群共享会话）只需替换此实现。
type sessionStore interface {
	// save 原子写入一个会话所需的全部键
	save(ctx context.Context, session authentication.DeviceSession, refreshToken string) error
	// resolve 用刷新令牌取回会话；凭证不存在或会话已失效返回 (nil, nil)
	resolve(ctx context.Context, refreshToken string) (*authentication.DeviceSession, error)
	// get 按会话 ID 取回会话；不存在或已失效返回 (nil, nil)
	get(ctx context.Context, sessionID string) (*authentication.DeviceSession, error)
	// list 返回有效会话，按建立时间倒序；顺带回收已过期但残留在索引里的成员
	list(ctx context.Context, userID string) ([]authentication.DeviceSession, error)
	// revoke 撤销指定会话；userID 非空时校验归属，归属不符按“未找到”处理
	revoke(ctx context.Context, userID, sessionID string) (bool, error)
	// revokeByToken 以刷新令牌为凭据撤销会话；返回 false 表示凭证已被消费或不存在
	revokeByToken(ctx context.Context, refreshToken string) (bool, error)
	// enforceLimit 按 MaxDevices/AutoRevokeOldest 裁剪超出的旧会话，返回被撤销的会话 ID
	enforceLimit(ctx context.Context, userID string) ([]string, error)
	// dropAll 撤销用户全部会话
	dropAll(ctx context.Context, userID string) error
}

// redisSessionStore sessionStore 的 Redis 实现
type redisSessionStore struct {
	client *redis.Client
	ttl    time.Duration
	// maxDevices 单用户并发会话上限，<=0 表示不限制
	maxDevices int
	// revokeOldest 达到上限时是否淘汰最旧会话
	revokeOldest bool
}

func newSessionStore(client *redis.Client, cfg Config) *redisSessionStore {
	return &redisSessionStore{
		client:       client,
		ttl:          cfg.RefreshTTL,
		maxDevices:   cfg.MaxDevices,
		revokeOldest: cfg.AutoRevokeOldest,
	}
}

// save 写入会话明细、正反向令牌映射与用户会话索引。
//
// 四条写命令走同一事务，避免出现“凭证能换令牌但设备列表看不到”
// 或“索引在但明细缺”的半截状态；也正因为原子，上层不再需要“先存后签发再回滚”。
func (s *redisSessionStore) save(ctx context.Context, session authentication.DeviceSession, refreshToken string) error {
	data, err := json.Marshal(session)
	if err != nil {
		return fmt.Errorf("marshal device session: %w", err)
	}

	ttl := s.remaining(session.CreatedAt)

	pipe := s.client.TxPipeline()
	pipe.Set(ctx, refreshKey(refreshToken), session.SessionID, ttl)
	pipe.Set(ctx, deviceKey(session.SessionID), data, ttl)
	pipe.Set(ctx, sessionTokenKey(session.SessionID), refreshToken, ttl)
	pipe.ZAdd(ctx, userIndexKey(session.UserID), redis.Z{
		// 分数用微秒而不是秒：同一秒内的多次登录会得分相同，
		// ZRANGE 对同分成员按字典序返回，“淘汰最旧”就会挑错一个
		Score:  float64(session.CreatedAt.UnixMicro()),
		Member: session.SessionID,
	})
	// 索引键的 TTL 跟随最新会话：只要还有活跃会话它就必须活着，
	// 空索引则由 list 的惰性回收或 dropAll 删除。
	pipe.Expire(ctx, userIndexKey(session.UserID), s.ttl)

	if _, err := pipe.Exec(ctx); err != nil {
		return fmt.Errorf("persist device session: %w", err)
	}
	return nil
}

func (s *redisSessionStore) get(ctx context.Context, sessionID string) (*authentication.DeviceSession, error) {
	data, err := s.client.Get(ctx, deviceKey(sessionID)).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read device session: %w", err)
	}

	var session authentication.DeviceSession
	if err := json.Unmarshal(data, &session); err != nil {
		return nil, fmt.Errorf("decode device session: %w", err)
	}
	if s.expired(&session) {
		return nil, nil
	}
	return &session, nil
}

// resolve 先由凭证定位会话 ID，再取明细。
//
// 明细缺失时凭证键可能仍在（两者 TTL 同批写入但淘汰时机可因手动删除错开），
// 顺手清掉凭证，避免一个查不到设备的令牌继续可刷新。
func (s *redisSessionStore) resolve(ctx context.Context, refreshToken string) (*authentication.DeviceSession, error) {
	sessionID, err := s.client.Get(ctx, refreshKey(refreshToken)).Result()
	if errors.Is(err, redis.Nil) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("lookup refresh token: %w", err)
	}

	session, err := s.get(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	if session == nil {
		if delErr := s.client.Del(ctx, refreshKey(refreshToken)).Err(); delErr != nil {
			logger.WithTrace(ctx).Warnw("session store: reap orphan refresh token failed",
				"session_id", sessionID, "error", delErr.Error())
		}
	}
	return session, nil
}

// list 读索引 → 一次 MGET 取明细 → 过滤并回收过期成员。
//
// 之所以要“顺手回收”：ZSET 成员没有独立 TTL，若不清理，长期运行的用户索引会
// 累积已失效的会话 ID，既拖慢 MGET 也让设备数上限被幽灵会话占位。
func (s *redisSessionStore) list(ctx context.Context, userID string) ([]authentication.DeviceSession, error) {
	indexKey := userIndexKey(userID)

	members, err := s.client.ZRevRangeWithScores(ctx, indexKey, 0, -1).Result()
	if err != nil {
		return nil, fmt.Errorf("list device sessions: %w", err)
	}
	if len(members) == 0 {
		return nil, nil
	}

	ids := make([]string, 0, len(members))
	for _, m := range members {
		ids = append(ids, fmt.Sprint(m.Member))
	}

	values, err := s.client.MGet(ctx, keysFrom(deviceKey, ids)...).Result()
	if err != nil {
		return nil, fmt.Errorf("read device sessions: %w", err)
	}

	now := utils.Now()
	sessions := make([]authentication.DeviceSession, 0, len(ids))
	var stale []interface{}

	for i, raw := range values {
		// nil 表示明细键已按 TTL 过期
		str, ok := raw.(string)
		if !ok {
			stale = append(stale, ids[i])
			continue
		}

		var session authentication.DeviceSession
		if err := json.Unmarshal([]byte(str), &session); err != nil {
			stale = append(stale, ids[i])
			continue
		}
		// score 或明细时间任一超期即视为失效（兼容旧数据里 created_at 缺失的情况）
		if session.CreatedAt.IsZero() {
			session.CreatedAt = time.UnixMicro(int64(members[i].Score))
		}
		if now.After(session.CreatedAt.Add(s.ttl)) {
			stale = append(stale, ids[i])
			continue
		}
		session.UserID = userID
		sessions = append(sessions, session)
	}

	s.reap(ctx, indexKey, stale, userID)

	return sessions, nil
}

// reap 从索引里剔除已失效的成员。
//
// 只按身份 ZREM，绝不整键 DEL：“全部成员都已失效”是读取时的历史快照，
// 期间并发登录可能已经往同一索引里塞了新会话，删键会让它变成
// “能继续刷新、但设备列表与上限治理都看不到”的幽灵会话。
// 最后一个成员被摘走时 Redis 会自动回收空 ZSET，无需手工删键。
func (s *redisSessionStore) reap(ctx context.Context, indexKey string, stale []interface{}, userID string) {
	if len(stale) == 0 {
		return
	}
	if err := s.client.ZRem(ctx, indexKey, stale...).Err(); err != nil {
		logger.WithTrace(ctx).Warnw("session store: reap stale sessions failed",
			"user_id", userID, "error", err.Error())
	}
}

// enforceLimit 裁剪超出上限的会话。
//
// auto_revoke_oldest=true（默认）时按建立时间踢掉最旧的几个，上限才是上限；
// false 时不挤占既有会话（下游要求“新登录总能成功”才需要），
// 只在超出时留一条 warn，避免“配置说限 5 个、实际无限”的静默失真。
// 无论哪种策略，被撤销的会话 ID 都回传应用层，由它决定是否进审计链路。
func (s *redisSessionStore) enforceLimit(ctx context.Context, userID string) ([]string, error) {
	if s.maxDevices <= 0 {
		return nil, nil
	}

	indexKey := userIndexKey(userID)
	// 一次取回全量成员（升序即“最旧优先”），淘汰对象只从这份快照里按身份挑。
	// 不能先用 ZCARD 算计数、再按重算的排名删：并发登录插入的新会话不在这份
	// 决策里，按排名删会把刚登记、本该保留的会话一并摘走（上限≤50，全量读成本可忽略）
	ids, err := s.client.ZRange(ctx, indexKey, 0, -1).Result()
	if err != nil {
		return nil, fmt.Errorf("list device sessions for limit: %w", err)
	}
	overflow := len(ids) - s.maxDevices
	if overflow <= 0 {
		return nil, nil
	}

	if !s.revokeOldest {
		logger.WithTrace(ctx).Warnw("device session limit exceeded without auto-revoke",
			"user_id", userID, "sessions", len(ids), "max_devices", s.maxDevices)
		return nil, nil
	}

	oldest := ids[:overflow]
	if err := s.removeMany(ctx, userID, oldest); err != nil {
		return nil, err
	}

	logger.WithTrace(ctx).Infow("revoked oldest device sessions",
		"user_id", userID, "revoked", len(oldest), "max_devices", s.maxDevices)
	return oldest, nil
}

// revoke 撤销单个会话，返回该会话此前是否存在。
//
// 归属不符时不做任何删除并按“不存在”返回：设备撤销接口的调用者已登录，
// 但既不泄露“这个 ID 属于别人”，也不给它第二次删除机会。
func (s *redisSessionStore) revoke(ctx context.Context, userID, sessionID string) (bool, error) {
	session, err := s.get(ctx, sessionID)
	if err != nil {
		return false, err
	}

	owner := userID
	if session != nil {
		if userID != "" && session.UserID != userID {
			return false, nil
		}
		if session.UserID != "" {
			owner = session.UserID
		}
	}
	// 明细已过期时只能靠调用方的 userID 定位索引；两者皆空则仅清理残留键，
	// 索引里的幽灵成员由 list 的惰性回收兜底
	if err := s.removeMany(ctx, owner, []string{sessionID}); err != nil {
		return false, err
	}
	return session != nil, nil
}

// revokeByToken 以“取走凭证”的方式撤销会话。
//
// GETDEL 是单命令原子操作：并发拿同一个刷新令牌重放时，只有一个请求能取到
// 会话 ID 拿到消费权，其余一律按“已被消费”处理。先用 GET 再 DEL 做不到这点，
// 两个请求会各自换出一个新会话，等于让一次性凭证被花两次。
func (s *redisSessionStore) revokeByToken(ctx context.Context, refreshToken string) (bool, error) {
	sessionID, err := s.client.GetDel(ctx, refreshKey(refreshToken)).Result()
	if errors.Is(err, redis.Nil) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("consume refresh token: %w", err)
	}
	if sessionID == "" {
		return false, nil
	}

	// 归属从明细里取；明细已过期时只能清掉反向映射与会话本身，
	// 索引里的幽灵成员由 list 的惰性回收兜底
	owner := ""
	session, err := s.get(ctx, sessionID)
	if err != nil {
		// 读失败与"键不存在"必须区分：前者是 Redis 故障，静默降级会让一次
		// 未完成的索引清理完全不留痕迹（owner 为空时 removeMany 跳过 ZREM，
		// 设备列表里会残留一个已撤销的幽灵成员）。仍继续撤销：令牌已消费，
		// 不因为取不到归属就把刷新链路打断
		logger.WithTrace(ctx).Warnw("session store: revoke failed to read session detail",
			"session_id", sessionID, "error", err.Error())
	} else if session != nil {
		owner = session.UserID
	}

	if err := s.removeMany(ctx, owner, []string{sessionID}); err != nil {
		return false, err
	}
	return true, nil
}

// dropAll 撤销用户全部会话，两次往返完成，避免逐条删除的 N+1。
//
// 只按快照里的会话 ID 批量 ZREM，不整键 DEL 索引：取快照与删键之间若有并发登录，
// DEL 会把刚插入的新会话成员一并抹掉，而它的明细键与刷新令牌仍然存在，
// 结果就是一个“能继续刷新、但设备列表与上限治理都看不到”的幽灵会话。
// 最后一个成员被摘走后 Redis 会自动回收空 ZSET，无需手工删键。
func (s *redisSessionStore) dropAll(ctx context.Context, userID string) error {
	indexKey := userIndexKey(userID)

	ids, err := s.client.ZRange(ctx, indexKey, 0, -1).Result()
	if err != nil {
		return fmt.Errorf("list sessions for revoke all: %w", err)
	}
	if len(ids) == 0 {
		return nil
	}

	return s.removeMany(ctx, userID, ids)
}

// removeMany 批量撤销会话：先取回各自的刷新令牌，再一次性删除全部相关键
func (s *redisSessionStore) removeMany(ctx context.Context, userID string, sessionIDs []string) error {
	tokens, err := s.client.MGet(ctx, keysFrom(sessionTokenKey, sessionIDs)...).Result()
	if err != nil {
		return fmt.Errorf("read session tokens: %w", err)
	}

	pipe := s.client.TxPipeline()
	for _, sessionID := range sessionIDs {
		pipe.Del(ctx, deviceKey(sessionID))
		pipe.Del(ctx, sessionTokenKey(sessionID))
	}
	for _, raw := range tokens {
		if token, ok := raw.(string); ok && token != "" {
			pipe.Del(ctx, refreshKey(token))
		}
	}
	if userID != "" {
		members := make([]interface{}, 0, len(sessionIDs))
		for _, sessionID := range sessionIDs {
			members = append(members, sessionID)
		}
		pipe.ZRem(ctx, userIndexKey(userID), members...)
	}

	if _, err := pipe.Exec(ctx); err != nil {
		return fmt.Errorf("revoke device sessions: %w", err)
	}
	return nil
}

// minKeyTTL 键 TTL 下限；Redis 的 0/负值会被当成“永不过期”，绝不能传入
const minKeyTTL = time.Second

// remaining 会话距绝对失效还剩多久。
//
// TTL 按 CreatedAt 递减而非“每次刷新重置”：令牌轮换沿用了旧会话的创建时间，
// 若键也跟着续期，一个持续刷新的会话就能永久存活，
// 与 list/expired 依据 CreatedAt+RefreshTTL 的绝对失效判定相矛盾。
func (s *redisSessionStore) remaining(createdAt time.Time) time.Duration {
	left := createdAt.Add(s.ttl).Sub(utils.Now())
	if left < minKeyTTL {
		return minKeyTTL
	}
	return left
}

// expired 明细键意外缺少 TTL 保护时的兜底判断
func (s *redisSessionStore) expired(session *authentication.DeviceSession) bool {
	if session.CreatedAt.IsZero() {
		return false
	}
	return utils.Now().After(session.CreatedAt.Add(s.ttl))
}

// keysFrom 把会话 ID 列表映射为 Redis 键
func keysFrom(keyOf func(string) string, ids []string) []string {
	keys := make([]string, 0, len(ids))
	for _, id := range ids {
		keys = append(keys, keyOf(id))
	}
	return keys
}
