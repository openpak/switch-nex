package smm2store

const fullSchema = `
ALTER TABLE smm2.users ADD COLUMN IF NOT EXISTS language smallint NOT NULL DEFAULT 0;
ALTER TABLE smm2.users ADD COLUMN IF NOT EXISTS comments_enabled boolean NOT NULL DEFAULT true;
ALTER TABLE smm2.users ADD COLUMN IF NOT EXISTS tags_enabled boolean NOT NULL DEFAULT true;
ALTER TABLE smm2.users ADD COLUMN IF NOT EXISTS is_official boolean NOT NULL DEFAULT false;
ALTER TABLE smm2.users ADD COLUMN IF NOT EXISTS maker_points integer NOT NULL DEFAULT 0;
ALTER TABLE smm2.users ADD COLUMN IF NOT EXISTS battle_rating integer NOT NULL DEFAULT 0;
ALTER TABLE smm2.users ADD COLUMN IF NOT EXISTS battle_rank smallint NOT NULL DEFAULT 1;
ALTER TABLE smm2.users ADD COLUMN IF NOT EXISTS versus_plays integer NOT NULL DEFAULT 0;
ALTER TABLE smm2.users ADD COLUMN IF NOT EXISTS versus_wins integer NOT NULL DEFAULT 0;
ALTER TABLE smm2.users ADD COLUMN IF NOT EXISTS versus_losses integer NOT NULL DEFAULT 0;
ALTER TABLE smm2.users ADD COLUMN IF NOT EXISTS versus_win_streak integer NOT NULL DEFAULT 0;
ALTER TABLE smm2.users ADD COLUMN IF NOT EXISTS versus_lose_streak integer NOT NULL DEFAULT 0;
ALTER TABLE smm2.users ADD COLUMN IF NOT EXISTS versus_disconnects integer NOT NULL DEFAULT 0;
ALTER TABLE smm2.users ADD COLUMN IF NOT EXISTS versus_kills integer NOT NULL DEFAULT 0;
ALTER TABLE smm2.users ADD COLUMN IF NOT EXISTS versus_killed integer NOT NULL DEFAULT 0;
ALTER TABLE smm2.users ADD COLUMN IF NOT EXISTS coop_plays integer NOT NULL DEFAULT 0;
ALTER TABLE smm2.users ADD COLUMN IF NOT EXISTS coop_clears integer NOT NULL DEFAULT 0;
ALTER TABLE smm2.users ADD COLUMN IF NOT EXISTS glicko_rate integer NOT NULL DEFAULT 1500;
ALTER TABLE smm2.users ADD COLUMN IF NOT EXISTS glicko_deviation integer NOT NULL DEFAULT 350;
ALTER TABLE smm2.users ADD COLUMN IF NOT EXISTS glicko_volatility integer NOT NULL DEFAULT 60;
ALTER TABLE smm2.users ADD COLUMN IF NOT EXISTS last_notif_read timestamptz NOT NULL DEFAULT to_timestamp(0);
ALTER TABLE smm2.users ADD COLUMN IF NOT EXISTS last_event_read timestamptz NOT NULL DEFAULT to_timestamp(0);

ALTER TABLE smm2.courses ADD COLUMN IF NOT EXISTS upload_time_ms integer NOT NULL DEFAULT 0;
ALTER TABLE smm2.courses ADD COLUMN IF NOT EXISTS boos bigint NOT NULL DEFAULT 0;
ALTER TABLE smm2.courses ADD COLUMN IF NOT EXISTS versus_plays bigint NOT NULL DEFAULT 0;
ALTER TABLE smm2.courses ADD COLUMN IF NOT EXISTS coop_plays bigint NOT NULL DEFAULT 0;
ALTER TABLE smm2.courses ADD COLUMN IF NOT EXISTS meta_blob bytea;
ALTER TABLE smm2.courses ADD COLUMN IF NOT EXISTS unk1 smallint NOT NULL DEFAULT 0;
ALTER TABLE smm2.courses ADD COLUMN IF NOT EXISTS unk2 integer NOT NULL DEFAULT 0;

ALTER TABLE smm2.results ADD COLUMN IF NOT EXISTS created timestamptz NOT NULL DEFAULT now();
ALTER TABLE smm2.votes ADD COLUMN IF NOT EXISTS created timestamptz NOT NULL DEFAULT now();

CREATE TABLE IF NOT EXISTS smm2.deaths (
  seq bigserial PRIMARY KEY,
  course bigint NOT NULL REFERENCES smm2.courses(data_id) ON DELETE CASCADE,
  player bigint NOT NULL REFERENCES smm2.users(pid) ON DELETE CASCADE,
  x integer NOT NULL,
  y integer NOT NULL,
  is_subworld boolean NOT NULL DEFAULT false,
  created timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS smm2_deaths_course ON smm2.deaths(course, seq DESC);

CREATE TABLE IF NOT EXISTS smm2.clothes (
  pid bigint NOT NULL REFERENCES smm2.users(pid) ON DELETE CASCADE,
  item_id integer NOT NULL,
  category integer NOT NULL,
  is_new boolean NOT NULL DEFAULT false,
  PRIMARY KEY (pid, item_id, category)
);

CREATE TABLE IF NOT EXISTS smm2.endless_runs (
  pid bigint NOT NULL REFERENCES smm2.users(pid) ON DELETE CASCADE,
  difficulty smallint NOT NULL CHECK (difficulty BETWEEN 0 AND 3),
  lives smallint NOT NULL,
  score integer NOT NULL DEFAULT 0,
  active_course bigint NOT NULL DEFAULT 0,
  state smallint NOT NULL DEFAULT 0,
  played_courses bigint[] NOT NULL DEFAULT '{}',
  started timestamptz NOT NULL DEFAULT now(),
  updated timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (pid, difficulty)
);
ALTER TABLE smm2.endless_runs ADD COLUMN IF NOT EXISTS coins smallint NOT NULL DEFAULT 0;
ALTER TABLE smm2.endless_runs ADD COLUMN IF NOT EXISTS points integer NOT NULL DEFAULT 0;
ALTER TABLE smm2.endless_runs ADD COLUMN IF NOT EXISTS play_history jsonb NOT NULL DEFAULT '[]'::jsonb;

CREATE TABLE IF NOT EXISTS smm2.endless_highscores (
  pid bigint NOT NULL REFERENCES smm2.users(pid) ON DELETE CASCADE,
  difficulty smallint NOT NULL CHECK (difficulty BETWEEN 0 AND 3),
  high_score integer NOT NULL DEFAULT 0,
  updated timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (pid, difficulty)
);
CREATE INDEX IF NOT EXISTS smm2_endless_hs_rank ON smm2.endless_highscores(difficulty, high_score DESC, updated ASC);

CREATE TABLE IF NOT EXISTS smm2.battle_sessions (
  pid bigint PRIMARY KEY REFERENCES smm2.users(pid) ON DELETE CASCADE,
  course bigint NOT NULL DEFAULT 0,
  gid bigint NOT NULL DEFAULT 0,
  mode smallint NOT NULL DEFAULT 0,
  started timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS smm2.world_maps (
  id text PRIMARY KEY,
  owner bigint NOT NULL UNIQUE REFERENCES smm2.users(pid) ON DELETE CASCADE,
  map_data bytea NOT NULL,
  course_ids bigint[] NOT NULL,
  thumbnail_id text NOT NULL DEFAULT '',
  thumbnail_size bigint NOT NULL DEFAULT 0,
  worlds smallint NOT NULL DEFAULT 1,
  levels smallint NOT NULL DEFAULT 1,
  planet_type smallint NOT NULL DEFAULT 0,
  unk5 integer NOT NULL DEFAULT 0,
  created timestamptz NOT NULL DEFAULT now(),
  updated timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS smm2.world_progress (
  world_id text NOT NULL REFERENCES smm2.world_maps(id) ON DELETE CASCADE,
  player bigint NOT NULL REFERENCES smm2.users(pid) ON DELETE CASCADE,
  u64_1 bigint NOT NULL DEFAULT 0,
  u64_2 bigint NOT NULL DEFAULT 0,
  b1 smallint NOT NULL DEFAULT 0,
  b2 smallint NOT NULL DEFAULT 0,
  b3 smallint NOT NULL DEFAULT 0,
  b4 smallint NOT NULL DEFAULT 0,
  b5 smallint NOT NULL DEFAULT 0,
  b6 smallint NOT NULL DEFAULT 0,
  u32_1 integer NOT NULL DEFAULT 0,
  u32_2 integer NOT NULL DEFAULT 0,
  progress_data bytea,
  cleared boolean NOT NULL DEFAULT false,
  updated timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (world_id, player)
);
CREATE INDEX IF NOT EXISTS smm2_world_progress_player ON smm2.world_progress(player, updated DESC);

CREATE TABLE IF NOT EXISTS smm2.event_courses (
  data_id bigint PRIMARY KEY,
  name text NOT NULL,
  description text NOT NULL DEFAULT '',
  style smallint NOT NULL DEFAULT 0,
  theme smallint NOT NULL DEFAULT 0,
  clear_condition bigint NOT NULL DEFAULT 0,
  clear_magnitude integer NOT NULL DEFAULT 0,
  body_size bigint NOT NULL DEFAULT 0,
  one_screen_size bigint NOT NULL DEFAULT 0,
  entire_size bigint NOT NULL DEFAULT 0,
  medal_gold_ms integer NOT NULL DEFAULT 20000,
  medal_silver_ms integer NOT NULL DEFAULT 35000,
  medal_bronze_ms integer NOT NULL DEFAULT 50000,
  start_time timestamptz NOT NULL DEFAULT now(),
  end_time timestamptz NOT NULL DEFAULT now() + interval '14 days',
  active boolean NOT NULL DEFAULT true,
  created timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS smm2.event_results (
  course bigint NOT NULL REFERENCES smm2.event_courses(data_id) ON DELETE CASCADE,
  player bigint NOT NULL REFERENCES smm2.users(pid) ON DELETE CASCADE,
  best_ms integer NOT NULL,
  ghost_id text NOT NULL DEFAULT '',
  ghost_size bigint NOT NULL DEFAULT 0,
  cleared boolean NOT NULL DEFAULT true,
  result_read boolean NOT NULL DEFAULT false,
  updated timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (course, player)
);
CREATE INDEX IF NOT EXISTS smm2_event_results_time ON smm2.event_results(course, best_ms ASC);

CREATE TABLE IF NOT EXISTS smm2.notifications (
  id text PRIMARY KEY,
  recipient bigint NOT NULL REFERENCES smm2.users(pid) ON DELETE CASCADE,
  actor bigint NOT NULL DEFAULT 0,
  course bigint NOT NULL DEFAULT 0,
  kind smallint NOT NULL DEFAULT 0,
  message text NOT NULL DEFAULT '',
  is_read boolean NOT NULL DEFAULT false,
  created timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS smm2_notifications_recip ON smm2.notifications(recipient, is_read, created DESC);

CREATE TABLE IF NOT EXISTS smm2.reports (
  id bigserial PRIMARY KEY,
  reporter bigint NOT NULL REFERENCES smm2.users(pid) ON DELETE CASCADE,
  target_kind smallint NOT NULL,
  target_id text NOT NULL,
  reason smallint NOT NULL DEFAULT 0,
  detail text NOT NULL DEFAULT '',
  created timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS smm2.schema_migrations (
  id text PRIMARY KEY,
  applied_at timestamptz NOT NULL DEFAULT now()
);
`

// smm2DifficultyForClearRate maps (clears, attempts) to SMM2 difficulty (0=Easy, 1=Normal, 2=Expert, 3=Super Expert).
func smm2DifficultyForClearRate(clears, attempts int64) int16 {
	if attempts <= 0 {
		return 0
	}
	rate := float64(clears) / float64(attempts)
	switch {
	case rate >= 0.25:
		return 0
	case rate >= 0.08:
		return 1
	case rate >= 0.02:
		return 2
	default:
		return 3
	}
}
