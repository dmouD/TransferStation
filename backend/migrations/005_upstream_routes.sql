-- 第三阶段增加独立上游。旧库不写入任何线路，原环境授权保持生效。
-- station 是平台标准池，其他值为商家编号。运营需要先登记授权线路再登记商家，
-- 因此这里不外键引用 providers。即使一个池的所有线路都停用，也不能退回旧授权。
CREATE TABLE upstream_routes (
 id text PRIMARY KEY CHECK(id ~ '^[a-z][a-z0-9_-]{0,31}$' AND id <> 'station'),
 provider text NOT NULL CHECK(provider ~ '^[a-z][a-z0-9_-]{0,31}$'),
 origin text NOT NULL CHECK(length(origin) BETWEEN 1 AND 512),
 -- AES-256-GCM 密文由随机 nonce、令牌和认证标签组成。主密钥仅来自部署环境。
 -- 独立用途的 HMAC 唯一索引防止同一上游授权被不同商家或线路重复使用。
 key_ciphertext bytea NOT NULL CHECK(octet_length(key_ciphertext) BETWEEN 29 AND 2076),
 key_digest text NOT NULL UNIQUE CHECK(key_digest ~ '^[0-9a-f]{64}$'),
 -- 数字越小优先级越高，只有同级候选参与权重分配。空数组表示不额外限制型号。
 priority integer NOT NULL CHECK(priority BETWEEN 0 AND 100),
 weight integer NOT NULL CHECK(weight BETWEEN 1 AND 1000),
 active boolean NOT NULL DEFAULT false,
 compact boolean NOT NULL DEFAULT false,
 models text[] NOT NULL DEFAULT '{}' CHECK(cardinality(models) <= 100),
 model_map jsonb NOT NULL DEFAULT '{}' CHECK(jsonb_typeof(model_map)='object'),
 -- 每次编辑递增 revision，凭据或型号映射变化还递增 generation，旧会话不能跨代续聊。
 revision integer NOT NULL DEFAULT 1 CHECK(revision >= 1),
 generation integer NOT NULL DEFAULT 1 CHECK(generation BETWEEN 1 AND revision),
 created timestamptz NOT NULL DEFAULT now(),
 updated timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX upstream_pool ON upstream_routes(provider, priority, id);
-- 不删除线路或自动迁移环境凭据。新增线路后，旧程序会忽略独立授权与停用状态，
-- 回退必须保留认识独立池的网关，不能靠删除表或密文恢复旧逻辑。
