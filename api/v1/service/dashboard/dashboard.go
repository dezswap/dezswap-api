package dashboard

import (
	"fmt"
	"time"

	"github.com/dezswap/dezswap-api/pkg/db/aggregator"
	"github.com/dezswap/dezswap-api/pkg/db/parser"
	"github.com/dezswap/dezswap-api/pkg/db/visibility"
	"github.com/dezswap/dezswap-api/pkg/dezswap"
	"github.com/pkg/errors"
	"gorm.io/gorm"
)

type dashboard struct {
	chainId string
	*gorm.DB
}

// Annualizes 7-day fee yield into APR.
const weekAprMultiplier = dezswap.SWAP_FEE * 365 / 7

var chartCriteriaByDuration = map[Duration]struct {
	Ago     string
	TruncBy string
}{
	// a month range with everyday data
	Month: {"1 month", "1 day"},
	// 3 months range with every week data
	Quarter: {"3 month", "1 week"},
	// 1 year range with every 2 weeks data
	Year: {"1 year", "2 week"},
	// 10 years range with every month data
	All: {"10 year", "1 month"},
}

var _ Dashboard = &dashboard{}

type tokenStat struct {
	Address          Addr
	Volume           string
	VolumeChange     string
	VolumeWeek       string
	VolumeWeekChange string
	Tvl              string
	TvlChange        string
	Commission       string
}

func NewDashboardService(chainId string, db *gorm.DB) Dashboard {
	return &dashboard{chainId, db}
}

// Aprs implements Dashboard.
func (d *dashboard) Aprs(duration Duration) (Aprs, error) {
	truncBy := chartCriteriaByDuration[duration].TruncBy
	intervalAgo := chartCriteriaByDuration[duration].Ago

	dateSeries := fmt.Sprintf(`
		SELECT
			cast(floor(extract(epoch from generate_series(
				date_trunc('day', now()),
                date_trunc('day', now() - interval '%s'),
				- interval '%s'
			) AT TIME ZONE 'UTC' + INTERVAL '1 day')) as int8) as timestamp
		`, intervalAgo, truncBy)

	var lastQuery string
	joinClause := `LEFT JOIN pair_stats_30m AS ps ON ps."timestamp" <= ds.timestamp`
	if duration != All {
		lastQuery = fmt.Sprintf(`
		last AS (SELECT p.id pair_id, COALESCE(MAX(ps.timestamp), 0) ts
		FROM pair p
    	LEFT JOIN (
        	SELECT pair_id, timestamp
        	FROM pair_stats_30m
        	WHERE chain_id = '%s'
          	AND timestamp < FLOOR(EXTRACT(EPOCH FROM DATE_TRUNC('day', NOW() - INTERVAL '%s')))) ps ON p.id = ps.pair_id
		GROUP BY p.id),
		`, d.chainId, intervalAgo)
		joinClause = `JOIN last ON true ` + joinClause + ` AND last.pair_id = ps.pair_id AND ps."timestamp" >= last.ts`
	}

	query := fmt.Sprintf(`
	WITH ds AS (%s), %s
	tvl AS (
		SELECT
			SUM(liquidity) AS tvl,
			t.timestamp
		FROM (
			SELECT DISTINCT ON (ps.pair_id, ds.timestamp)
				ps.pair_id AS pair_id,
				liquidity0_in_price + liquidity1_in_price AS liquidity,
				ds.timestamp AS timestamp
			FROM
				ds %s
			WHERE
				ps.chain_id = ?
			ORDER BY
				ds.timestamp DESC,
				ps.pair_id,
				ps. "timestamp" DESC
		) AS t
	GROUP BY
		t.timestamp
	ORDER BY
		t.timestamp
	),
	volume7d AS (
		SELECT
			COALESCE(SUM(ps.volume0_in_price),0) AS volume,
			ds.timestamp
		FROM
			ds
		LEFT JOIN pair_stats_30m AS ps ON ps. "timestamp" <= ds.timestamp
			AND ps. "timestamp" > (ds.timestamp - EXTRACT(EPOCH FROM INTERVAL '7 days'))
			AND ps.chain_id = ?
		GROUP BY
			ds.timestamp
		ORDER BY
			ds.timestamp
	)
	SELECT
		v.volume / t.tvl * %f AS apr,
		TO_TIMESTAMP(ds.timestamp) at time zone 'UTC' - interval '1 day' AS timestamp
	FROM
		ds
	JOIN tvl AS t ON ds.timestamp = t.timestamp
	JOIN volume7d AS v ON ds.timestamp = v.timestamp
	ORDER BY ds.timestamp;
	`, dateSeries, lastQuery, joinClause, weekAprMultiplier)

	aprs := Aprs{}
	if err := d.Raw(visibility.Query(query), d.chainId, d.chainId).Scan(&aprs).Error; err != nil {
		return nil, errors.Wrap(err, "dashboard.Aprs")
	}
	return aprs, nil
}

// AprsOf implements Dashboard.
func (d *dashboard) AprsOf(pool Addr, duration Duration) ([]Apr, error) {
	truncBy := chartCriteriaByDuration[duration].TruncBy
	intervalAgo := chartCriteriaByDuration[duration].Ago

	dateSeries := fmt.Sprintf(`
		SELECT
			cast(floor(extract(epoch from generate_series(
				date_trunc('day', now()),
                date_trunc('day', now() - interval '%s'),
				- interval '%s'
			) AT TIME ZONE 'UTC' + INTERVAL '1 day')) as int8) as timestamp
		`, intervalAgo, truncBy)

	query := fmt.Sprintf(`
	WITH ds AS (%s),
	tvl AS (
		SELECT
			SUM(liquidity) AS tvl,
			t.timestamp
		FROM (
			SELECT DISTINCT ON (ps.pair_id, ds.timestamp)
				ps.pair_id AS pair_id,
				liquidity0_in_price + liquidity1_in_price AS liquidity,
				ds.timestamp AS timestamp
			FROM
				ds
			LEFT JOIN pair_stats_30m AS ps ON ps. "timestamp" <= ds.timestamp
			LEFT JOIN pair AS p ON ps.pair_id = p.id
			WHERE
				ps.chain_id = '%s'
			AND
				p.contract = ?
			ORDER BY
				ds.timestamp DESC,
				ps.pair_id,
				ps. "timestamp" DESC
		) AS t
	GROUP BY
		t.timestamp
	ORDER BY
		t.timestamp
	),
	volume7d AS (
		SELECT
			COALESCE(SUM(ps.volume0_in_price),0) AS volume,
			ds.timestamp
		FROM
			ds
		LEFT JOIN pair AS p ON p.chain_id = '%s'
			AND p.contract = ?
		LEFT JOIN pair_stats_30m AS ps ON ps.pair_id = p.id
			AND ps. "timestamp" <= ds.timestamp
			AND ps. "timestamp" > (ds.timestamp - EXTRACT(EPOCH FROM INTERVAL '7 days'))
			AND ps.chain_id = '%s'
		GROUP BY
			ds.timestamp
		ORDER BY
			ds.timestamp
	)
	SELECT
		v.volume / t.tvl * %f AS apr,
		TO_TIMESTAMP(ds.timestamp) at time zone 'UTC' - interval '1 day' AS timestamp
	FROM
		ds
	JOIN tvl AS t ON ds.timestamp = t.timestamp
	JOIN volume7d AS v ON ds.timestamp = v.timestamp
	ORDER BY ds.timestamp;
	`, dateSeries, d.chainId, d.chainId, d.chainId, weekAprMultiplier)

	aprs := Aprs{}
	if err := d.Raw(visibility.Query(query), pool, pool).Scan(&aprs).Error; err != nil {
		return nil, errors.Wrap(err, "dashboard.AprsOf")
	}
	return aprs, nil
}

// Pools implements Dashboard.
func (d *dashboard) Pools(tokens ...Addr) (Pools, error) {
	current, mins := time.Now().Truncate(time.Hour), time.Now().Minute()
	if mins < 30 {
		current = current.Add(time.Minute * -30)
	}
	dayAgo, sevenDaysAgo := current.Add(time.Hour*-24), current.Add(time.Hour*-24*7)
	tvl := func(at time.Time) string {
		return fmt.Sprintf(`
			SELECT DISTINCT ON (pair_id)
				pair_id,
				(liquidity0_in_price + liquidity1_in_price) AS tvl
			FROM
				pair_stats_30m
			WHERE
				chain_id = '%s'
			AND
				timestamp <= extract(epoch from '%s'::timestamptz)
			ORDER BY pair_id, timestamp DESC`,
			d.chainId, at.UTC().Format(time.DateTime),
		)
	}
	volume := func(from, to time.Time) string {
		return fmt.Sprintf(`
		SELECT
			ps.pair_id,
			SUM(volume0_in_price) AS volume
		FROM
			pair_stats_30m as ps
		WHERE
			ps.chain_id = '%s'
		AND
			ps."timestamp" > extract(epoch from '%s'::timestamptz)
		AND
			ps."timestamp" <= extract(epoch from '%s'::timestamptz)
		GROUP BY
			ps.pair_id
		ORDER BY ps.pair_id ASC
		`, d.chainId, from.UTC().Format(time.DateTime), to.UTC().Format(time.DateTime))
	}
	query := fmt.Sprintf(
		`WITH
			tvls AS (%s),
			volume1d AS (%s),
			volume7d AS (%s)
		SELECT
			p.contract AS address,
	        CONCAT(t0.symbol, '-', t1.symbol) AS symbols,
			coalesce(t.tvl,0) as tvl,
			coalesce(v1.volume,0) as volume,
			coalesce(v1.volume * %f,0) as fee,
			coalesce(v7.volume/NULLIF(t.tvl, 0) * %f,0) as apr
		FROM
			pair AS p
			LEFT JOIN tvls AS t ON t.pair_id = p.id
			LEFT JOIN volume1d AS v1 ON v1.pair_id = p.id
			LEFT JOIN volume7d AS v7 ON v7.pair_id = p.id
            LEFT JOIN tokens AS t0 ON p.chain_id = t0.chain_id AND p.asset0 = t0.address
            LEFT JOIN tokens AS t1 ON p.chain_id = t1.chain_id AND p.asset1 = t1.address
		WHERE
			p.chain_id = '%s'
		`,
		tvl(current), volume(dayAgo, current), volume(sevenDaysAgo, current), dezswap.SWAP_FEE, weekAprMultiplier, d.chainId,
	)

	orderBy := `ORDER BY p.contract`
	pools := Pools{}
	var tx *gorm.DB
	if len(tokens) > 0 {
		tokensCond := " AND (p.asset0 in ? OR p.asset1 in ?)"
		tx = d.Raw(visibility.Query(query+tokensCond+orderBy), tokens, tokens)
	} else {
		tx = d.Raw(visibility.Query(query + orderBy))
	}
	if err := tx.Scan(&pools).Error; err != nil {
		return nil, errors.Wrap(err, "dashboard.Pools")
	}

	return pools, nil
}

// PoolDetail implements Dashboard.
func (d *dashboard) PoolDetail(addr Addr) (PoolDetail, error) {
	detail := PoolDetail{}
	var err error

	detail.Recent, err = d.RecentOf(addr)
	if err != nil {
		return detail, errors.Wrap(err, "dashboard.PoolDetail")
	}
	detail.Txs, err = d.Txs(TX_TYPE_ALL, addr)
	if err != nil {
		return detail, errors.Wrap(err, "dashboard.PoolDetail")
	}

	return detail, nil
}

// TODO(): try to use gorm to implement this and RecentOf when the bug is fixed
// /	   currently subQuery seems to be broken in gorm. result from the raw query and gorm is different
//
// Recent implements Dashboard.
func (d *dashboard) Recent() (Recent, error) {
	current, mins := time.Now().Truncate(time.Hour), time.Now().Minute()
	if mins < 30 {
		current = current.Add(time.Minute * -30)
	}
	dayAgo, twoDaysAgo := current.Add(time.Hour*-24), current.Add(time.Hour*-24*2)
	sevenDaysAgo, eightDaysAgo := current.Add(time.Hour*-24*7), current.Add(time.Hour*-24*8)
	tvl := func(at time.Time) string {
		return fmt.Sprintf(`
		SELECT
			SUM(ps.liquidity0_in_price + ps.liquidity1_in_price) AS tvl
		FROM
			pair_stats_30m as ps
			JOIN (
				SELECT
					pair_id,
					MAX(timestamp) AS timestamp
				FROM
					pair_stats_30m
				WHERE
					chain_id = '%s'
				AND
					timestamp <= extract(epoch from '%s'::timestamptz)
				GROUP BY
					pair_id) AS latests ON ps.pair_id = latests.pair_id
			AND ps.timestamp = latests.timestamp`, d.chainId, at.UTC().Format(time.DateTime),
		)
	}
	volume := func(from, to time.Time) string {
		return fmt.Sprintf(`
		SELECT
			SUM(volume0_in_price) AS volume
		FROM
			pair_stats_30m
		WHERE
			chain_id = '%s'
		AND
			"timestamp" > extract(epoch from '%s'::timestamptz)
		AND
			"timestamp" <= extract(epoch from '%s'::timestamptz)
		`, d.chainId, from.UTC().Format(time.DateTime), to.UTC().Format(time.DateTime))
	}

	query := fmt.Sprintf(`
		WITH tvl AS (%s),
			prev_tvl AS (%s),
			volume AS (%s),
			prev_volume AS (%s),
			volume7d as (%s),
			prev_volume7d as (%s)
		SELECT
			tvl.tvl AS tvl,
			COALESCE((tvl.tvl / NULLIF(prev_tvl.tvl, 0) - 1)::float4, 0) AS tvl_change_rate,
			volume.volume AS volume,
			COALESCE((volume.volume / NULLIF(prev_volume.volume, 0) - 1)::float4, 0) AS volume_change_rate,
			volume.volume * %f as fee,
			COALESCE((volume.volume / NULLIF(prev_volume.volume, 0) - 1)::float4, 0) AS fee_change_rate,
			COALESCE(volume7d.volume / NULLIF(tvl.tvl, 0), 0) * %f as apr,
			COALESCE((volume7d.volume / NULLIF(tvl.tvl, 0)) / NULLIF(prev_volume7d.volume / NULLIF(prev_tvl.tvl, 0), 0) - 1, 0) AS apr_change_rate
		FROM
			tvl, prev_tvl, volume, prev_volume, volume7d, prev_volume7d;
	`, tvl(current), tvl(dayAgo), volume(dayAgo, current), volume(twoDaysAgo, dayAgo), volume(sevenDaysAgo, current), volume(eightDaysAgo, dayAgo), dezswap.SWAP_FEE, weekAprMultiplier)
	recent := Recent{}
	if err := d.Raw(visibility.Query(query)).Scan(&recent).Error; err != nil {
		return recent, errors.Wrap(err, "dashboard.Recent")
	}
	return recent, nil
}

// TODO(): try to use gorm to implement this and RecentOf when the bug is fixed
// /	   currently subquery seems to be broken in gorm. result from the raw query and gorm is different
// Recent implements Dashboard.
func (d *dashboard) RecentOf(pairContractAddr Addr) (Recent, error) {
	current, mins := time.Now().Truncate(time.Hour), time.Now().Minute()
	if mins < 30 {
		current = current.Add(time.Minute * -30)
	}
	dayAgo, twoDaysAgo := current.Add(time.Hour*-24), current.Add(time.Hour*-48)
	sevenDaysAgo, eightDaysAgo := current.Add(time.Hour*-24*7), current.Add(time.Hour*-24*8)
	tvl := func(at time.Time) string {
		return fmt.Sprintf(`
		SELECT
			COALESCE(SUM(ps.liquidity0_in_price + ps.liquidity1_in_price), 0) AS tvl
		FROM
			pair_stats_30m as ps
			JOIN (
				SELECT
					ps0.pair_id,
					MAX(ps0.timestamp) AS timestamp
				FROM
					pair_stats_30m as ps0
				JOIN pair as p ON ps0.pair_id = p.id
				WHERE
					ps0.chain_id = '%s'
				AND p.contract = ?
				AND
					ps0.timestamp <= extract(epoch from '%s'::timestamptz)
				GROUP BY
					ps0.pair_id) AS latests ON ps.pair_id = latests.pair_id
			AND ps.timestamp = latests.timestamp`, d.chainId, at.UTC().Format(time.DateTime),
		)
	}
	volume := func(from, to time.Time) string {
		return fmt.Sprintf(`
		SELECT
			COALESCE(SUM(ps0.volume0_in_price), 0) AS volume
		FROM
			pair_stats_30m as ps0
			JOIN pair as p ON ps0.pair_id = p.id
		WHERE
			ps0.chain_id = '%s'
		AND p.contract = ?
		AND
			ps0."timestamp" > extract(epoch from '%s'::timestamptz)
		AND
			ps0."timestamp" <= extract(epoch from '%s'::timestamptz)
		`, d.chainId, from.UTC().Format(time.DateTime), to.UTC().Format(time.DateTime))
	}

	query := fmt.Sprintf(`
		WITH tvl AS (%s),
			prev_tvl AS (%s),
			volume AS (%s),
			prev_volume AS (%s),
			volume7d as (%s),
			prev_volume7d as (%s)
		SELECT
            exists(select 1 from pair where chain_id = '%s' and contract = ?) pool_exists,
			tvl.tvl AS tvl,
			COALESCE((tvl.tvl / NULLIF(prev_tvl.tvl, 0) - 1)::float4, 0) AS tvl_change_rate,
			volume.volume AS volume,
			COALESCE((volume.volume / NULLIF(prev_volume.volume, 0) - 1)::float4, 0) AS volume_change_rate,
			volume.volume * %f as fee,
			COALESCE((volume.volume / NULLIF(prev_volume.volume, 0) - 1)::float4, 0) AS fee_change_rate,
			COALESCE(volume7d.volume / NULLIF(tvl.tvl, 0), 0) * %f as apr,
			COALESCE((volume7d.volume / NULLIF(tvl.tvl, 0)) / NULLIF(prev_volume7d.volume / NULLIF(prev_tvl.tvl, 0), 0) - 1, 0) AS apr_change_rate
		FROM
			tvl, prev_tvl, volume, prev_volume, volume7d, prev_volume7d
	`, tvl(current), tvl(dayAgo), volume(dayAgo, current), volume(twoDaysAgo, dayAgo), volume(sevenDaysAgo, current), volume(eightDaysAgo, dayAgo), d.chainId, dezswap.SWAP_FEE, weekAprMultiplier)
	recent := Recent{}
	if err := d.Raw(visibility.Query(query), pairContractAddr, pairContractAddr, pairContractAddr, pairContractAddr, pairContractAddr, pairContractAddr, pairContractAddr).Scan(&recent).Error; err != nil {
		return recent, errors.Wrap(err, "dashboard.RecentOf")
	}
	return recent, nil
}

// Statistic implements Dashboard.
func (d *dashboard) Statistic(addr ...Addr) (st Statistic, err error) {
	subDau := d.dau(addr...)
	subTxCnts := d.txCounts(addr...)
	subFees := d.fees(addr...)

	query := `
	WITH time_range AS (
			SELECT generate_series(
				date_trunc('day', now() - interval '1 month'),
				date_trunc('day', now()),
				interval '1 day'
			) AT TIME ZONE 'UTC' as timestamp
		),
		dau AS (?),
		tx_counts AS (?),
		fees AS (?)
	SELECT
		dau.address_count,
		tx_counts.tx_count,
		coalesce(fees.fee,0) as fee,
		time_range.timestamp
	FROM
		time_range
		LEFT JOIN dau ON dau.timestamp = time_range.timestamp
		LEFT JOIN tx_counts ON time_range.timestamp = tx_counts.timestamp
		LEFT JOIN fees ON time_range.timestamp = fees.timestamp
	ORDER BY time_range.timestamp ASC
	`

	st = Statistic{}
	if err := d.Raw(visibility.Query(query), subDau, subTxCnts, subFees).Scan(&st).Error; err != nil {
		return nil, errors.Wrap(err, "dashboard.Statistic")
	}
	return st, nil
}

// Tokens implements Dashboard.
func (d *dashboard) Tokens() (Tokens, error) {
	var tokens []Token
	var err error
	if tokens, err = d.tokenPrice(); err != nil {
		return nil, errors.Wrap(err, "dashboard.Tokens")
	}

	var tokenDetails Tokens
	if tokenDetails, err = d.tokenDetails(); err != nil {
		return nil, errors.Wrap(err, "dashboard.Tokens")
	}

	statMap := make(map[Addr]Token, len(tokenDetails))
	for _, s := range tokenDetails {
		statMap[s.Addr] = s
	}

	for i, t := range tokens {
		if stat, ok := statMap[t.Addr]; ok {
			t.Volume = stat.Volume
			t.VolumeChange = stat.VolumeChange
			t.Volume7d = stat.Volume7d
			t.Volume7dChange = stat.Volume7dChange
			t.Tvl = stat.Tvl
			t.TvlChange = stat.TvlChange
			t.Commission = stat.Commission
		} else {
			t.Volume = "0"
			t.VolumeChange = "0"
			t.Volume7d = "0"
			t.Volume7dChange = "0"
			t.Tvl = "0"
			t.TvlChange = "0"
			t.Commission = "0"
		}
		tokens[i] = t
	}

	return tokens, nil
}

func (d *dashboard) tokenPrice(addr ...Addr) (Tokens, error) {
	query := `
select t.address as addr, coalesce(p.price, 0) price,
       floor((coalesce(p.price, 0)-coalesce(p24h.price, 0))/coalesce(p.price, 1)*10000)/100 as price_change
from tokens t
    left join (
        select token_id, price
        from price p
            join (
                select max(id) id
                from price
                group by token_id) t on p.id = t.id
        union
        select distinct price_token_id, 1
        from price) p on t.id = p.token_id
    left join (
        select token_id, price
        from price p
            join (
                select max(id) id
                from price
                where height <= (select coalesce(max(height), 0) from parsed_tx
                  where chain_id = ? and timestamp <= extract(epoch from now() - interval '1 day'))
                group by token_id) t on p.id = t.id
        union
        select distinct price_token_id, 1
        from price) p24h on t.id = p24h.token_id
where t.chain_id = ?
`
	var tokens []Token
	var tx *gorm.DB
	if len(addr) > 0 {
		query += ` and t.address in ?`
		tx = d.Raw(visibility.Query(query), d.chainId, d.chainId, addr)
	} else {
		query += ` and t.symbol != 'uLP' order by t.id`
		tx = d.Raw(visibility.Query(query), d.chainId, d.chainId)
	}

	if err := tx.Find(&tokens).Error; err != nil {
		return nil, err
	}

	return tokens, nil
}

func (d *dashboard) tokenDetails(addr ...Addr) (Tokens, error) {
	targetCTEs, args := d.tokenDetailsTargetCTEs(addr...)

	query := fmt.Sprintf(`
WITH
%s,
recent_48h AS (
    SELECT
        ps.pair_id,
        SUM(CASE
            WHEN ps.timestamp >= extract(epoch from now() - interval '1 day')
            THEN ps.volume0_in_price ELSE 0 END) AS vol0_24h,
        SUM(CASE
            WHEN ps.timestamp >= extract(epoch from now() - interval '1 day')
            THEN ps.volume1_in_price ELSE 0 END) AS vol1_24h,
        SUM(CASE
            WHEN ps.timestamp < extract(epoch from now() - interval '1 day')
            THEN ps.volume0_in_price ELSE 0 END) AS vol0_prev,
        SUM(CASE
            WHEN ps.timestamp < extract(epoch from now() - interval '1 day')
            THEN ps.volume1_in_price ELSE 0 END) AS vol1_prev,
        SUM(CASE
            WHEN ps.timestamp >= extract(epoch from now() - interval '1 day')
            THEN ps.commission0_in_price ELSE 0 END) AS com0_24h,
        SUM(CASE
            WHEN ps.timestamp >= extract(epoch from now() - interval '1 day')
            THEN ps.commission1_in_price ELSE 0 END) AS com1_24h
    FROM pair_stats_recent ps
    JOIN target_pairs p ON p.id = ps.pair_id
    WHERE ps.chain_id = ?
    GROUP BY ps.pair_id
),
recent_14d AS (
    SELECT
        ps.pair_id,
        SUM(CASE
            WHEN ps.timestamp >= extract(epoch from now() - interval '7 day')
            THEN ps.volume0_in_price ELSE 0 END) AS vol0_7d,
        SUM(CASE
            WHEN ps.timestamp >= extract(epoch from now() - interval '7 day')
            THEN ps.volume1_in_price ELSE 0 END) AS vol1_7d,
        SUM(CASE
            WHEN ps.timestamp < extract(epoch from now() - interval '7 day')
             AND ps.timestamp >= extract(epoch from now() - interval '14 day')
            THEN ps.volume0_in_price ELSE 0 END) AS vol0_prev,
        SUM(CASE
            WHEN ps.timestamp < extract(epoch from now() - interval '7 day')
             AND ps.timestamp >= extract(epoch from now() - interval '14 day')
            THEN ps.volume1_in_price ELSE 0 END) AS vol1_prev
    FROM pair_stats_30m ps
    JOIN target_pairs p ON p.id = ps.pair_id
    WHERE ps.chain_id = ?
      AND ps.timestamp >= extract(epoch from now() - interval '14 day')
    GROUP BY ps.pair_id
),
latest_pair_tvl AS (
    SELECT DISTINCT ON (ps.pair_id)
        ps.pair_id,
        ps.liquidity0_in_price,
        ps.liquidity1_in_price
    FROM pair_stats_30m ps
    JOIN target_pairs p ON p.id = ps.pair_id
    WHERE ps.chain_id = ?
    ORDER BY ps.pair_id, ps.timestamp DESC
),
pair_tvl_24h_before AS (
    SELECT DISTINCT ON (ps.pair_id)
        ps.pair_id,
        ps.liquidity0_in_price,
        ps.liquidity1_in_price
    FROM pair_stats_30m ps
    JOIN target_pairs p ON p.id = ps.pair_id
    WHERE ps.chain_id = ?
      AND ps.timestamp < extract(epoch from now() - interval '1 day')
    ORDER BY ps.pair_id, ps.timestamp DESC
)
SELECT
    address,
    volume_24h AS volume,
    (volume_24h - volume_24h_before) / GREATEST(volume_24h_before, 1) AS volume_change,
    volume_7d AS volume_week,
    (volume_7d + volume_24h - volume_7d_before) / GREATEST(volume_7d_before, 1) AS volume_week_change,
    tvl AS tvl,
    (tvl - tvl_24h_before) / GREATEST(tvl_24h_before, 1) AS tvl_change,
    commission AS commission
FROM (
	SELECT
        t.address,
        COALESCE(SUM(CASE WHEN p.asset0 = t.address THEN r.vol0_24h ELSE r.vol1_24h END), 0) AS volume_24h,
        COALESCE(SUM(CASE WHEN p.asset0 = t.address THEN r.vol0_prev ELSE r.vol1_prev END), 0) AS volume_24h_before,
        COALESCE(SUM(CASE WHEN p.asset0 = t.address THEN r14.vol0_7d ELSE r14.vol1_7d END), 0) AS volume_7d,
        COALESCE(SUM(CASE WHEN p.asset0 = t.address THEN r14.vol0_prev ELSE r14.vol1_prev END), 0) AS volume_7d_before,
        COALESCE(SUM(CASE WHEN p.asset0 = t.address THEN r.com0_24h ELSE r.com1_24h END), 0) AS commission,
        COALESCE(SUM(CASE WHEN p.asset0 = t.address THEN l.liquidity0_in_price ELSE l.liquidity1_in_price END), 0) AS tvl,
        COALESCE(SUM(CASE WHEN p.asset0 = t.address THEN lb.liquidity0_in_price ELSE lb.liquidity1_in_price END), 0) AS tvl_24h_before
    FROM target_tokens t
		LEFT JOIN target_pairs p ON p.asset0 = t.address OR p.asset1 = t.address
		LEFT JOIN recent_48h r ON r.pair_id = p.id
		LEFT JOIN recent_14d r14 ON r14.pair_id = p.id
		LEFT JOIN latest_pair_tvl l ON l.pair_id = p.id
		LEFT JOIN pair_tvl_24h_before lb ON lb.pair_id = p.id
    GROUP BY t.address
) t
`, targetCTEs)

	args = append(args, d.chainId, d.chainId, d.chainId, d.chainId)
	var stats []tokenStat
	if err := d.Raw(visibility.Query(query), args...).Find(&stats).Error; err != nil {
		return nil, err
	}

	return tokenStatsToTokens(stats), nil
}

// tokenDetailsTargetCTEs scopes all tokens when addr is empty, or one token and its pairs otherwise.
func (d *dashboard) tokenDetailsTargetCTEs(addr ...Addr) (string, []any) {
	if len(addr) == 0 {
		return `
target_tokens AS (
    SELECT address
    FROM tokens
    WHERE chain_id = ?
),
target_pairs AS (
    SELECT id, asset0, asset1
    FROM pair
    WHERE chain_id = ?
)`, []any{d.chainId, d.chainId}
	}

	return `
target_tokens AS (
    SELECT address
    FROM tokens
    WHERE chain_id = ?
      AND address = ?
),
target_pairs AS (
    SELECT id, asset0, asset1
    FROM pair
    WHERE chain_id = ?
      AND (asset0 = ? OR asset1 = ?)
)`, []any{d.chainId, addr[0], d.chainId, addr[0], addr[0]}
}

// tokenStatsToTokens maps raw token aggregate rows to the public token DTOs.
func tokenStatsToTokens(stats []tokenStat) Tokens {
	tokens := make(Tokens, len(stats))
	for i, s := range stats {
		tokens[i] = Token{
			Addr:           s.Address,
			Volume:         s.Volume,
			VolumeChange:   s.VolumeChange,
			Volume7d:       s.VolumeWeek,
			Volume7dChange: s.VolumeWeekChange,
			Tvl:            s.Tvl,
			TvlChange:      s.TvlChange,
			Commission:     s.Commission,
		}
	}

	return tokens
}

func (d *dashboard) Token(addr Addr) (Token, error) {
	var token Token
	if tokens, err := d.tokenPrice(addr); err != nil {
		return Token{}, errors.Wrap(err, "dashboard.Token")
	} else {
		if len(tokens) == 0 {
			return Token{}, nil
		}
		token = tokens[0]
	}

	var tokenDetail Token
	if details, err := d.tokenDetails(addr); err != nil {
		return Token{}, errors.Wrap(err, "dashboard.Token")
	} else {
		if len(details) > 0 {
			tokenDetail = details[0]
		}
	}

	if tokenDetail.Addr == addr {
		token.Volume = tokenDetail.Volume
		token.VolumeChange = tokenDetail.VolumeChange
		token.Volume7d = tokenDetail.Volume7d
		token.Volume7dChange = tokenDetail.Volume7dChange
		token.Tvl = tokenDetail.Tvl
		token.TvlChange = tokenDetail.TvlChange
		token.Commission = tokenDetail.Commission
	} else {
		token.Volume = "0"
		token.VolumeChange = "0"
		token.Volume7d = "0"
		token.Volume7dChange = "0"
		token.Tvl = "0"
		token.TvlChange = "0"
		token.Commission = "0"
	}

	return token, nil
}

func (d *dashboard) TokenVolumes(addr Addr, itv Duration) (TokenChart, error) {
	query := `
select cast(extract(epoch from make_date(year_utc, month_utc, 1)::timestamp + INTERVAL '1 month - 1 day') as BIGINT) as timestamp, -- last day of month
       coalesce(sum(volume), 0) as value
from (
    select year_utc, month_utc,
           case when p.asset0 = t.address then sum(ps.volume0_in_price) else sum(ps.volume1_in_price) end as volume
    from pair_stats_30m ps
    join pair p on p.id = ps.pair_id
    join tokens t on p.chain_id = t.chain_id and (p.asset0 = t.address or p.asset1 = t.address)
    where ps.chain_id = ?
      and t.address = ?
    group by year_utc, month_utc, day_utc, p.asset0, t.address
) t
group by year_utc, month_utc
order by year_utc, month_utc
`
	switch itv {
	case Month:
		query = `
select cast(extract(epoch from make_date(year_utc, month_utc, day_utc)::timestamp) as BIGINT) as timestamp, coalesce(sum(volume), 0) as value
from (
    select year_utc, month_utc, day_utc,
           case when p.asset0 = t.address then sum(ps.volume0_in_price) else sum(ps.volume1_in_price) end as volume
    from pair_stats_30m ps
    join pair p on p.id = ps.pair_id
    join tokens t on p.chain_id = t.chain_id and (p.asset0 = t.address or p.asset1 = t.address)
    where ps.chain_id = ?
      and t.address = ?
      and ps.timestamp >= extract(epoch from date_trunc('day', now()) - interval '1 month')
    group by year_utc, month_utc, day_utc, p.asset0, t.address
) t
group by year_utc, month_utc, day_utc
order by year_utc, month_utc, day_utc
`
	case Quarter:
		query = `
select cast(extract(epoch from eow) as BIGINT) as timestamp, coalesce(sum(volume), 0)  as value
from (
    select date_trunc('week', to_timestamp(timestamp) at time zone 'UTC') + interval '6 days' as eow, -- last day of week
           case when p.asset0 = t.address then sum(ps.volume0_in_price) else sum(ps.volume1_in_price) end as volume
    from pair_stats_30m ps
    join pair p on p.id = ps.pair_id
    join tokens t on p.chain_id = t.chain_id and (p.asset0 = t.address or p.asset1 = t.address)
    where ps.chain_id = ?
      and t.address = ?
      and ps.timestamp >= extract(epoch from date_trunc('day', now()) - interval '3 month')
    group by eow, p.asset0, t.address
) t
group by eow
order by eow
`
	case Year:
		query = `
select cast(extract(epoch from eow2) as BIGINT) as timestamp,
		coalesce(sum(volume), 0) as value
from (
    select eow2, case when p.asset0 = t.address then sum(ps.volume0_in_price) else sum(ps.volume1_in_price) end as volume
    from (select case when mod(cast(extract(week from to_timestamp(timestamp)) as bigint),2) = 0 then
                     date_trunc('week', to_timestamp(timestamp) at time zone 'UTC') + interval '6 days' -- last day of the 2nd week
                 else
                     date_trunc('week', to_timestamp(timestamp) at time zone 'UTC') + interval '13 days' -- next week's last day of the 1st week
                 end as eow2, *
          from pair_stats_30m
          where chain_id = ?
            and timestamp >= extract(epoch from date_trunc('day', now()) - interval '1 year')) ps
    join pair p on p.id = ps.pair_id
    join tokens t on p.chain_id = t.chain_id and (p.asset0 = t.address or p.asset1 = t.address)
    where t.address = ?
    group by eow2, p.asset0, t.address
) t
group by eow2
order by eow2
`
	}
	var chart TokenChart
	if tx := d.Raw(visibility.Query(query), d.chainId, addr).Find(&chart); tx.Error != nil {
		return TokenChart{}, errors.Wrap(tx.Error, "dashboard.TokenVolumes")
	}

	return chart, nil
}

func (d *dashboard) TokenTvls(addr Addr, itv Duration) (TokenChart, error) {
	query := `
select cast(extract(epoch from make_date(year_utc, month_utc, 1)::timestamp + INTERVAL '1 month - 1 day') as BIGINT) as timestamp, -- last day of month
       sum(tvl) as value
from (select distinct pair_id, year_utc, month_utc,
           case when p.asset0 = t.address then
               first_value(ps.liquidity0_in_price) over (partition by pair_id, year_utc, month_utc order by timestamp desc)
           else
               first_value(ps.liquidity1_in_price) over (partition by pair_id, year_utc, month_utc order by timestamp desc)
           end as tvl
    from pair_stats_30m ps
    join pair p on p.id = ps.pair_id
    join tokens t on p.chain_id = t.chain_id and (p.asset0 = t.address or p.asset1 = t.address)
    where ps.chain_id = ?
      and t.address = ?) t
group by year_utc, month_utc
order by year_utc, month_utc
`
	switch itv {
	case Month:
		query = `
select cast(extract(epoch from make_date(year_utc, month_utc, day_utc)::timestamp) as BIGINT) as timestamp, sum(tvl) as value
from (select distinct pair_id, year_utc, month_utc, day_utc,
           case when p.asset0 = t.address then
               first_value(ps.liquidity0_in_price) over (partition by pair_id, year_utc, month_utc, day_utc order by timestamp desc)
           else
               first_value(ps.liquidity1_in_price) over (partition by pair_id, year_utc, month_utc, day_utc order by timestamp desc)
           end as tvl
    from pair_stats_30m ps
    join pair p on p.id = ps.pair_id
    join tokens t on p.chain_id = t.chain_id and (p.asset0 = t.address or p.asset1 = t.address)
    where ps.chain_id = ?
      and t.address = ?
      and ps.timestamp >= extract(epoch from date_trunc('day', now()) - interval '1 month')) t
group by year_utc, month_utc, day_utc
order by year_utc, month_utc, day_utc
`
	case Quarter:
		query = `
select cast(extract(epoch from eow) as BIGINT) as timestamp, sum(tvl) as value
from (select distinct pair_id, eow,
           case when p.asset0 = t.address then
               first_value(ps.liquidity0_in_price) over (partition by pair_id, eow order by timestamp desc)
           else
               first_value(ps.liquidity1_in_price) over (partition by pair_id, eow order by timestamp desc)
           end as tvl
    from (select date_trunc('week', to_timestamp(timestamp) at time zone 'UTC') + interval '6 days' as eow, -- last day of week
                 *
          from pair_stats_30m
          where chain_id = ?
            and timestamp >= extract(epoch from date_trunc('day', now()) - interval '3 month')) ps
    join pair p on p.id = ps.pair_id
    join tokens t on p.chain_id = t.chain_id and (p.asset0 = t.address or p.asset1 = t.address)
    where t.address = ?) t
group by eow
order by eow
`
	case Year:
		query = `
select cast(extract(epoch from eow2) as BIGINT) as timestamp, sum(tvl) as value
from (select distinct on (pair_id, eow2)
           pair_id, eow2,
           case when p.asset0 = t.address then
               first_value(ps.liquidity0_in_price) over (partition by pair_id, year_utc, eow2 order by timestamp desc)
           else
               first_value(ps.liquidity1_in_price) over (partition by pair_id, year_utc, eow2 order by timestamp desc)
           end as tvl
    from (select case when mod(cast(extract(week from to_timestamp(timestamp)) as bigint),2) = 0 then
                     date_trunc('week', to_timestamp(timestamp) at time zone 'UTC') + interval '6 days' -- last day of the 2nd week
                 else
                     date_trunc('week', to_timestamp(timestamp) at time zone 'UTC') + interval '13 days' -- next week's last day of the 1st week
                 end as eow2,
                 *
          from pair_stats_30m
          where chain_id = ?
            and timestamp >= extract(epoch from date_trunc('day', now()) - interval '1 year')) ps
    join pair p on p.id = ps.pair_id
    join tokens t on p.chain_id = t.chain_id and (p.asset0 = t.address or p.asset1 = t.address)
    where t.address = ?) t
group by eow2
order by eow2
`
	}
	var chart TokenChart
	if tx := d.Raw(visibility.Query(query), d.chainId, addr).Find(&chart); tx.Error != nil {
		return TokenChart{}, errors.Wrap(tx.Error, "dashboard.TokenTvls")
	}

	return chart, nil
}

func (d *dashboard) TokenPrices(addr Addr, itv Duration) (TokenChart, error) {
	query := `
select distinct cast(extract(epoch from make_date(year_utc, month_utc, 1)::timestamp + INTERVAL '1 month - 1 day') as BIGINT) as timestamp, -- last day of month
                first_value(price) over (partition by year_utc, month_utc order by height desc) as value
from (select p.height,
             cast(extract(year from to_timestamp(pt.timestamp) at time zone 'UTC') as int) year_utc,
             cast(extract(month from to_timestamp(pt.timestamp) at time zone 'UTC') as int) month_utc,
             p.price
      from price p
          join parsed_tx pt on p.chain_id = pt.chain_id and p.tx_id = pt.id
      where pt.chain_id = ?
        and (pt.asset0 = ? or pt.asset1 = ?)) t
`
	switch itv {
	case Month:
		query = `
select distinct cast(extract(epoch from make_date(year_utc, month_utc, day_utc)::timestamp) as BIGINT) as timestamp,
                first_value(price) over (partition by year_utc, month_utc, day_utc order by height desc) as value
from (select p.height,
             cast(extract(year from to_timestamp(pt.timestamp) at time zone 'UTC') as int) year_utc,
             cast(extract(month from to_timestamp(pt.timestamp) at time zone 'UTC') as int) month_utc,
             cast(extract(day from to_timestamp(pt.timestamp) at time zone 'UTC') as int) day_utc,
             p.price
      from price p
          join parsed_tx pt on p.chain_id = pt.chain_id and p.tx_id = pt.id
      where pt.chain_id = ?
        and (pt.asset0 = ? or pt.asset1 = ?)
        and pt.timestamp >= extract(epoch from date_trunc('day', now()) - interval '1 month')) t
`
	case Quarter:
		query = `
select distinct cast(extract(epoch from week) as BIGINT) as timestamp,
                first_value(price) over (partition by year_utc, week order by height desc) as value
from (select p.height,
             cast(extract(year from to_timestamp(pt.timestamp) at time zone 'UTC') as int) year_utc,
             date_trunc('week', to_timestamp(timestamp) at time zone 'UTC') + interval '6 days' as week, -- last day of week
             p.price
      from price p
          join parsed_tx pt on p.chain_id = pt.chain_id and p.tx_id = pt.id
      where pt.chain_id = ?
        and (pt.asset0 = ? or pt.asset1 = ?)
        and pt.timestamp >= extract(epoch from date_trunc('day', now()) - interval '3 month')) t
`
	case Year:
		query = `
select distinct cast(extract(epoch from eow2) as BIGINT) as timestamp,
                first_value(price) over (partition by eow2 order by height desc) as value
from (select p.height, eow2, p.price
      from price p
          join (select case when mod(cast(extract(week from to_timestamp(timestamp)) as bigint),2) = 0 then
                           date_trunc('week', to_timestamp(timestamp) at time zone 'UTC') + interval '6 days' -- last day of the 2nd week
                       else
                           date_trunc('week', to_timestamp(timestamp) at time zone 'UTC') + interval '13 days' -- next week's last day of the 1st week
                       end as eow2,
                       *
                from parsed_tx
                where chain_id = ?
                  and (asset0 = ? or asset1 = ?)
                  and timestamp >= extract(epoch from date_trunc('day', now()) - interval '1 year')) pt on p.chain_id = pt.chain_id and p.tx_id = pt.id) t
`
	}

	whereClause := `
 where not exists ( -- target token must not be a price token
    select address
    from tokens t join (
        select distinct price_token_id from price where chain_id = ?) p on t.id = p.price_token_id
    where address = ?
    )
`
	orderByClause := `
 order by timestamp asc
`

	var chart TokenChart
	if tx := d.Raw(visibility.Query(query+whereClause+orderByClause), d.chainId, addr, addr, d.chainId, addr).Find(&chart); tx.Error != nil {
		return TokenChart{}, errors.Wrap(tx.Error, "dashboard.TokenPrices")
	}

	return chart, nil
}

// Tvls implements Dashboard.
func (d *dashboard) Tvls(duration Duration) (Tvls, error) {
	truncBy := chartCriteriaByDuration[duration].TruncBy
	intervalAgo := chartCriteriaByDuration[duration].Ago

	dateSeries := fmt.Sprintf(`
		SELECT
			cast(floor(extract(epoch from generate_series(
				date_trunc('day', now()),
                date_trunc('day', now() - interval '%s'),
				- interval '%s'
			) AT TIME ZONE 'UTC' + INTERVAL '1 day')) as int8) as timestamp
		`, intervalAgo, truncBy)

	var lastQuery string
	joinClause := `LEFT JOIN pair_stats_30m AS ps ON ps."timestamp" <= ds.timestamp`
	if duration != All {
		lastQuery = fmt.Sprintf(`
		, last AS (SELECT p.id pair_id, COALESCE(MAX(ps.timestamp), 0) ts
		FROM pair p
    	LEFT JOIN (
        	SELECT pair_id, timestamp
        	FROM pair_stats_30m
        	WHERE chain_id = '%s'
          	AND timestamp < FLOOR(EXTRACT(EPOCH FROM DATE_TRUNC('day', NOW() - INTERVAL '%s')))) ps ON p.id = ps.pair_id
		GROUP BY p.id)
		`, d.chainId, intervalAgo)
		joinClause = `JOIN last ON true ` + joinClause + ` AND last.pair_id = ps.pair_id AND ps.timestamp >= last.ts`
	}

	query := fmt.Sprintf(`
        WITH ds AS (%s)%s
		SELECT
			SUM(liquidity) AS tvl,
			TO_TIMESTAMP(t.timestamp)  AT TIME ZONE 'UTC' - INTERVAL '1 day' AS timestamp
		FROM ( SELECT DISTINCT ON (ps.pair_id, ds.timestamp)
				ps.pair_id AS pair_id,
				liquidity0_in_price + liquidity1_in_price  AS liquidity,
				ds.timestamp AS timestamp,
				ps. "timestamp" AS ps_timestamp
			FROM ds %s
			WHERE ps.chain_id = ?
		ORDER BY
			ds.timestamp DESC,
			ps.pair_id,
			ps."timestamp" DESC) AS t
		GROUP BY
			t.timestamp
		ORDER BY
			t.timestamp
	`, dateSeries, lastQuery, joinClause)

	tvls := Tvls{}
	if err := d.Raw(visibility.Query(query), d.chainId).Scan(&tvls).Error; err != nil {
		return nil, errors.Wrap(err, "dashboard.Tvls")
	}
	return tvls, nil
}

// TvlsOf implements Dashboard.
func (d *dashboard) TvlsOf(addr Addr, duration Duration) ([]Tvl, error) {
	truncBy := chartCriteriaByDuration[duration].TruncBy
	intervalAgo := chartCriteriaByDuration[duration].Ago

	dateSeries := fmt.Sprintf(`
		SELECT
			cast(floor(extract(epoch from generate_series(
				date_trunc('day', now()),
                date_trunc('day', now() - interval '%s'),
				- interval '%s'
			) AT TIME ZONE 'UTC' + INTERVAL '1 day')) as int8) as timestamp
		`, intervalAgo, truncBy)

	query := fmt.Sprintf(`
		SELECT
			SUM(liquidity) AS tvl,
			TO_TIMESTAMP(t.timestamp)  AT TIME ZONE 'UTC' - INTERVAL '1 day' AS timestamp
		FROM ( SELECT DISTINCT ON (ps.pair_id, ds.timestamp)
				ps.pair_id AS pair_id,
				liquidity0_in_price + liquidity1_in_price  AS liquidity,
				ds.timestamp AS timestamp,
				ps. "timestamp" AS ps_timestamp
			FROM
				(%s) ds
			LEFT JOIN pair_stats_30m AS ps ON ps. "timestamp" <= ds.timestamp
			LEFT JOIN pair AS p ON ps.pair_id = p.id
			WHERE
				ps.chain_id = ?
			AND
				p.contract = ?
		ORDER BY
			ds.timestamp DESC,
			ps.pair_id,
			ps. "timestamp" DESC) AS t
		GROUP BY
			t.timestamp
		ORDER BY
			t.timestamp
	`, dateSeries)

	tvls := Tvls{}
	if err := d.Raw(visibility.Query(query), d.chainId, addr).Scan(&tvls).Error; err != nil {
		return nil, errors.Wrap(err, "dashboard.TvlsOf")
	}
	return tvls, nil
}

// Txs implements Dashboard.
func (d *dashboard) Txs(txType TxType, addr ...Addr) (Txs, error) {
	m := parser.ParsedTx{}
	subQuery := d.DB.Model(&m).Where(visibility.Assets("parsed_tx")).Where("chain_id = ? AND type != 'transfer'", d.chainId).Order("timestamp DESC").Limit(100)
	if txType != TX_TYPE_ALL {
		subQuery = subQuery.Where("type = ?", string(txType))
	}
	if len(addr) > 0 {
		subQuery = subQuery.Where("contract = ?", string(addr[0]))
	}

	query := d.DB.Select(
		`pt.type AS action,
		pt.hash AS hash,
		pt.contract AS address,
		pt.sender AS sender,
		pt.asset0 AS asset0,
		t0.symbol AS asset0_symbol,
		pt.asset0_amount::text AS asset0_amount,
		pt.asset1 AS asset1,
		t1.symbol AS asset1_symbol,
		pt.asset1_amount::text AS asset1_amount,
		COALESCE(
			ABS(CASE WHEN pt.type = 'swap' THEN
					CASE WHEN pr0.price IS NOT NULL
						THEN pr0.price * pt.asset0_amount / POWER(10, t0.decimals)
						ELSE pr1.price * pt.asset1_amount / POWER(10, t1.decimals)
					END
				ELSE
					CASE WHEN pr0.price IS NOT NULL
						THEN pr0.price * pt.asset0_amount * 2 / POWER(10, t0.decimals)
						ELSE pr1.price * pt.asset1_amount * 2 / POWER(10, t1.decimals)
					END
			END), 0)::text AS total_value,
		TO_TIMESTAMP(pt."timestamp") AT TIME ZONE 'UTC' as timestamp`,
	// price_tx_id_idx scans all of price for a token with no earlier quote; the row comparison steers the planner to price_token_id_tx_id_idx.
	).Table("(?) AS pt", subQuery).Joins(fmt.Sprintf(`
		JOIN tokens AS t0 ON pt.asset0 = t0.address AND pt.chain_id = t0.chain_id
		JOIN tokens AS t1 ON pt.asset1 = t1.address AND pt.chain_id = t1.chain_id
		LEFT JOIN LATERAL (SELECT price FROM price p WHERE %s AND p.token_id = t0.id AND (p.token_id, p.tx_id) <= (t0.id, pt.id) ORDER BY p.tx_id DESC LIMIT 1) pr0 ON TRUE
		LEFT JOIN LATERAL (SELECT price FROM price p WHERE %s AND p.token_id = t1.id AND (p.token_id, p.tx_id) <= (t1.id, pt.id) ORDER BY p.tx_id DESC LIMIT 1) pr1 ON TRUE
	`, visibility.Price("p"), visibility.Price("p")),
	).Order(`pt. "timestamp" DESC`)

	txs := Txs{}
	if err := query.Scan(&txs).Error; err != nil {
		return nil, errors.Wrap(err, "dashboard.Txs")
	}
	return txs, nil
}

// TxsOfToken implements Dashboard.
func (d *dashboard) TxsOfToken(txType TxType, tokenAddrs ...Addr) (Txs, error) {
	m := parser.ParsedTx{}
	subQuery := d.DB.Model(&m).Where(visibility.Assets("parsed_tx")).Where("chain_id = ? AND type != 'transfer'", d.chainId).Order("timestamp DESC").Limit(100)
	if txType != TX_TYPE_ALL {
		subQuery = subQuery.Where("type = ?", string(txType))
	}
	if len(tokenAddrs) > 0 {
		subQuery = subQuery.Where("asset0 IN ? OR asset1 IN ?", tokenAddrs, tokenAddrs)
	}

	query := d.DB.Select(`
		pt.type AS action,
		pt.hash AS hash,
		pt.contract AS address,
		pt.sender AS sender,
		pt.asset0 AS asset0,
		t0.symbol AS asset0_symbol,
		pt.asset0_amount::text AS asset0_amount,
		pt.asset1 AS asset1,
		t1.symbol AS asset1_symbol,
		pt.asset1_amount::text AS asset1_amount,
		COALESCE(
			ABS(CASE WHEN pt.type = 'swap' THEN
					CASE WHEN pr0.price IS NOT NULL
						THEN pr0.price * pt.asset0_amount / POWER(10, t0.decimals)
						ELSE pr1.price * pt.asset1_amount / POWER(10, t1.decimals)
					END
				ELSE
					CASE WHEN pr0.price IS NOT NULL
						THEN pr0.price * pt.asset0_amount * 2 / POWER(10, t0.decimals)
						ELSE pr1.price * pt.asset1_amount * 2 / POWER(10, t1.decimals)
					END
			END), 0)::text AS total_value,
		TO_TIMESTAMP(pt."timestamp") AT TIME ZONE 'UTC' as timestamp`,
	// price_tx_id_idx scans all of price for a token with no earlier quote; the row comparison steers the planner to price_token_id_tx_id_idx.
	).Table("(?) AS pt", subQuery).Joins(fmt.Sprintf(`
		JOIN tokens AS t0 ON pt.asset0 = t0.address AND pt.chain_id = t0.chain_id
		JOIN tokens AS t1 ON pt.asset1 = t1.address AND pt.chain_id = t1.chain_id
		LEFT JOIN LATERAL (SELECT price FROM price p WHERE %s AND p.token_id = t0.id AND (p.token_id, p.tx_id) <= (t0.id, pt.id) ORDER BY p.tx_id DESC LIMIT 1) pr0 ON TRUE
		LEFT JOIN LATERAL (SELECT price FROM price p WHERE %s AND p.token_id = t1.id AND (p.token_id, p.tx_id) <= (t1.id, pt.id) ORDER BY p.tx_id DESC LIMIT 1) pr1 ON TRUE
	`, visibility.Price("p"), visibility.Price("p")),
	).Order(`pt. "timestamp" DESC`)

	txs := Txs{}
	if err := query.Scan(&txs).Error; err != nil {
		return nil, errors.Wrap(err, "dashboard.TxsOfToken")
	}
	return txs, nil
}

// Volumes implements Dashboard.
func (d *dashboard) Volumes(duration Duration) (Volumes, error) {
	truncBy := chartCriteriaByDuration[duration].TruncBy
	intervalAgo := chartCriteriaByDuration[duration].Ago
	query := fmt.Sprintf(`
with ds as (
	select cast(floor(extract(epoch from generate_series(
				date_trunc('day', now()),
                date_trunc('day', now() - interval '%s'),
				- interval '%s'
			) at time zone 'UTC' + interval '1 day')) as int8) as timestamp
    )
select sum(volume0_in_price) as volume,
       to_timestamp(ds.timestamp) at time zone 'UTC' - interval '1 day' as timestamp
from pair_stats_30m ps
    join ds on ps.timestamp <= ds.timestamp
        and ps.timestamp > extract(epoch from to_timestamp(ds.timestamp) - interval '%s')
where ps.chain_id = ?
  and ps.timestamp > extract(epoch from date_trunc('day', now() - interval '%s'))
group by ds.timestamp
order by ds.timestamp
`, intervalAgo, truncBy, truncBy, intervalAgo)

	volumes := Volumes{}
	if err := d.Raw(visibility.Query(query), d.chainId).Scan(&volumes).Error; err != nil {
		return nil, errors.Wrap(err, "dashboard.Volumes")
	}
	return volumes, nil
}

// VolumesOf implements Dashboard.
func (d *dashboard) VolumesOf(addr Addr, duration Duration) (Volumes, error) {
	truncBy := chartCriteriaByDuration[duration].TruncBy
	intervalAgo := chartCriteriaByDuration[duration].Ago
	query := fmt.Sprintf(`
with ds as (
	select cast(floor(extract(epoch from generate_series(
				date_trunc('day', now()),
                date_trunc('day', now() - interval '%s'),
				- interval '%s'
			) at time zone 'UTC' + interval '1 day')) as int8) as timestamp
    )
select sum(volume0_in_price) as volume,
       to_timestamp(ds.timestamp) at time zone 'UTC' - interval '1 day' as timestamp
from pair_stats_30m ps
    join pair as p on ps.pair_id = p.id
    join ds on ps.timestamp <= ds.timestamp
        and ps.timestamp > extract(epoch from to_timestamp(ds.timestamp) - interval '%s')
where ps.chain_id = ?
  and p.contract = ?
  and ps.timestamp > extract(epoch from date_trunc('day', now() - interval '%s'))
group by ds.timestamp
order by ds.timestamp
`, intervalAgo, truncBy, truncBy, intervalAgo)

	volumes := Volumes{}
	if err := d.Raw(visibility.Query(query), d.chainId, addr).Scan(&volumes).Error; err != nil {
		return nil, errors.Wrap(err, "dashboard.VolumesOf")
	}
	return volumes, nil
}

// Fees implements Dashboard.
func (d *dashboard) Fees(duration Duration) ([]Fee, error) {
	truncBy := chartCriteriaByDuration[duration].TruncBy
	intervalAgo := chartCriteriaByDuration[duration].Ago
	query := fmt.Sprintf(`
with ds as (
	select cast(floor(extract(epoch from generate_series(
				date_trunc('day', now()),
                date_trunc('day', now() - interval '%s'),
				- interval '%s'
			) at time zone 'UTC' + interval '1 day')) as int8) as timestamp
    )
select sum(ps.volume0_in_price) * %f as fee,
       to_timestamp(ds.timestamp) at time zone 'UTC' - interval '1 day' as timestamp
from pair_stats_30m ps
    join ds on ps.timestamp <= ds.timestamp
        and ps.timestamp > extract(epoch from to_timestamp(ds.timestamp) - interval '%s')
where ps.chain_id = ?
  and ps.timestamp > extract(epoch from date_trunc('day', now() - interval '%s'))
group by ds.timestamp
order by ds.timestamp
`, intervalAgo, truncBy, dezswap.SWAP_FEE, truncBy, intervalAgo)

	fees := Fees{}
	if err := d.Raw(visibility.Query(query), d.chainId).Scan(&fees).Error; err != nil {
		return nil, errors.Wrap(err, "dashboard.Fees")
	}
	return fees, nil
}

// FeesOf implements Dashboard.
func (d *dashboard) FeesOf(addr Addr, duration Duration) ([]Fee, error) {
	truncBy := chartCriteriaByDuration[duration].TruncBy
	intervalAgo := chartCriteriaByDuration[duration].Ago
	query := fmt.Sprintf(`
with ds as (
	select cast(floor(extract(epoch from generate_series(
				date_trunc('day', now()),
                date_trunc('day', now() - interval '%s'),
				- interval '%s'
			) at time zone 'UTC' + interval '1 day')) as int8) as timestamp
    )
select sum(ps.volume0_in_price) * %f as fee,
       to_timestamp(ds.timestamp) at time zone 'UTC' - interval '1 day' as timestamp
from pair_stats_30m ps
    join pair as p on ps.pair_id = p.id
    join ds on ps.timestamp <= ds.timestamp
        and ps.timestamp > extract(epoch from to_timestamp(ds.timestamp) - interval '%s')
where ps.chain_id = ?
  and p.contract = ?
  and ps.timestamp > extract(epoch from date_trunc('day', now() - interval '%s'))
group by ds.timestamp
order by ds.timestamp
`, intervalAgo, truncBy, dezswap.SWAP_FEE, truncBy, intervalAgo)

	fees := Fees{}
	if err := d.Raw(visibility.Query(query), d.chainId, addr).Scan(&fees).Error; err != nil {
		return nil, errors.Wrap(err, "dashboard.FeesOf")
	}
	return fees, nil
}

func (d *dashboard) fees(addr ...Addr) *gorm.DB {
	m := aggregator.PairStats30m{}
	query := d.DB.Model(
		&m,
	).Select(
		"SUM(commission0_in_price + commission1_in_price) AS fee, DATE_TRUNC('day', TO_TIMESTAMP(timestamp)) AS timestamp",
	).Where(
		fmt.Sprintf("%s.chain_id = ?", m.TableName()), d.chainId,
	).Where(
		"timestamp >= extract(epoch from DATE_TRUNC('day', NOW() - INTERVAL '1 month'))",
	).Group(
		"DATE_TRUNC('day', TO_TIMESTAMP(timestamp))",
	).Order(
		"DATE_TRUNC('day', TO_TIMESTAMP(timestamp)) ASC",
	)

	if len(addr) > 0 {
		joinMsg := fmt.Sprintf("LEFT JOIN pair AS P ON %s.pair_id = P.id", m.TableName())
		query = query.Where("P.contract = ?", string(addr[0])).Joins(joinMsg)
	}

	return query
}

func (d *dashboard) dau(addr ...Addr) *gorm.DB {
	m := parser.ParsedTx{}
	query := d.DB.Model(
		&m,
	).Select(`
		COUNT(DISTINCT sender) AS address_count,
		DATE_TRUNC('day', TO_TIMESTAMP(timestamp)) AT TIME ZONE 'UTC' AS timestamp`,
	).Where(
		fmt.Sprintf("%s.chain_id = ?", m.TableName()), d.chainId,
	).Where(
		"timestamp >= extract(epoch from DATE_TRUNC('day', NOW() - INTERVAL '1 month'))",
	).Group(
		"DATE_TRUNC('day', TO_TIMESTAMP(timestamp))",
	).Order(
		"DATE_TRUNC('day', TO_TIMESTAMP(timestamp)) ASC",
	)

	if len(addr) > 0 {
		query = query.Where(fmt.Sprintf("%s.contract = ?", m.TableName()), addr[0])
	}
	return query
}

func (d *dashboard) txCounts(addr ...Addr) *gorm.DB {
	m := parser.ParsedTx{}
	query := d.DB.Model(
		&m,
	).Select(`
		COUNT(*) AS tx_count,
		DATE_TRUNC('day', TO_TIMESTAMP(timestamp)) AS timestamp`,
	).Where(
		fmt.Sprintf("%s.chain_id = ?", m.TableName()), d.chainId,
	).Where(
		"timestamp >= extract(epoch from DATE_TRUNC('day', NOW() - INTERVAL '1 month'))",
	).Group(
		"DATE_TRUNC('day', TO_TIMESTAMP(timestamp))",
	).Order(
		"DATE_TRUNC('day', TO_TIMESTAMP(timestamp)) ASC",
	)

	if len(addr) > 0 {
		query = query.Where(fmt.Sprintf("%s.contract = ?", m.TableName()), addr[0])
	}

	return query
}
