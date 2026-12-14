--
-- PostgreSQL database dump
--


-- Dumped from database version 18.6
-- Dumped by pg_dump version 18.6

SET statement_timeout = 0;
SET lock_timeout = 0;
SET idle_in_transaction_session_timeout = 0;
SET transaction_timeout = 0;
SET client_encoding = 'UTF8';
SET standard_conforming_strings = on;
SET check_function_bodies = false;
SET xmloption = content;
SET client_min_messages = warning;
SET row_security = off;

--
-- Name: public; Type: SCHEMA; Schema: -; Owner: -
--



--
-- Name: SCHEMA public; Type: COMMENT; Schema: -; Owner: -
--

COMMENT ON SCHEMA public IS 'standard public schema';


--
-- Name: reject_test_pending(); Type: FUNCTION; Schema: public; Owner: -
--

CREATE FUNCTION public.reject_test_pending() RETURNS trigger
    LANGUAGE plpgsql
    AS $$ BEGIN IF NEW.detail->>'request_id'='rollback' THEN RAISE EXCEPTION 'injected canonical failure'; END IF; RETURN NEW; END $$;


SET default_tablespace = '';

SET default_table_access_method = heap;

--
-- Name: accounts; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.accounts (
    id bigint NOT NULL
);


--
-- Name: groups; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.groups (
    id bigint NOT NULL,
    deleted_at timestamp with time zone
);


--
-- Name: usage_billing_dedup; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.usage_billing_dedup (
    id bigint NOT NULL,
    request_id text,
    api_key_id bigint,
    request_fingerprint text
);


--
-- Name: usage_billing_dedup_id_seq; Type: SEQUENCE; Schema: public; Owner: -
--

CREATE SEQUENCE public.usage_billing_dedup_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;


--
-- Name: usage_billing_dedup_id_seq; Type: SEQUENCE OWNED BY; Schema: public; Owner: -
--

ALTER SEQUENCE public.usage_billing_dedup_id_seq OWNED BY public.usage_billing_dedup.id;


--
-- Name: usage_billing_dedup_archive; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.usage_billing_dedup_archive (
    id bigint DEFAULT nextval('public.usage_billing_dedup_id_seq'::regclass) CONSTRAINT usage_billing_dedup_id_not_null NOT NULL,
    request_id text,
    api_key_id bigint,
    request_fingerprint text
);


--
-- Name: usage_logs; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.usage_logs (
    id bigint NOT NULL,
    user_id bigint,
    api_key_id bigint,
    account_id bigint,
    request_id text,
    model text,
    requested_model text,
    upstream_model text,
    upstream_response_model text,
    upstream_model_mismatch boolean,
    group_id bigint,
    subscription_id bigint,
    input_tokens integer,
    output_tokens integer,
    cache_creation_tokens integer,
    cache_read_tokens integer,
    cache_creation_5m_tokens integer,
    cache_creation_1h_tokens integer,
    image_output_tokens integer,
    image_output_cost numeric,
    image_input_tokens integer,
    image_input_cost numeric,
    input_cost numeric,
    output_cost numeric,
    cache_creation_cost numeric,
    cache_read_cost numeric,
    total_cost numeric,
    actual_cost numeric,
    rate_multiplier numeric,
    account_rate_multiplier numeric,
    billing_type smallint,
    request_type smallint,
    stream boolean,
    openai_ws_mode boolean,
    duration_ms integer,
    first_token_ms integer,
    user_agent text,
    ip_address text,
    image_count integer,
    image_size text,
    image_input_size text,
    image_output_size text,
    image_size_source text,
    image_size_breakdown jsonb,
    video_count integer,
    video_resolution text,
    video_duration_seconds integer,
    service_tier text,
    reasoning_effort text,
    requested_reasoning_effort text,
    inbound_endpoint text,
    upstream_endpoint text,
    cache_ttl_overridden boolean,
    long_context_billing_applied boolean,
    channel_id bigint,
    model_mapping_chain text,
    billing_tier text,
    billing_mode text,
    account_stats_cost numeric,
    upstream_request_id text,
    session_id text,
    native_compaction_v2 boolean,
    cache_creation_30m_tokens integer,
    cache_creation_12h_tokens integer,
    created_at timestamp with time zone
);


--
-- Name: usage_logs_id_seq; Type: SEQUENCE; Schema: public; Owner: -
--

CREATE SEQUENCE public.usage_logs_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;


--
-- Name: usage_logs_id_seq; Type: SEQUENCE OWNED BY; Schema: public; Owner: -
--

ALTER SEQUENCE public.usage_logs_id_seq OWNED BY public.usage_logs.id;


--
-- Name: user_subscriptions; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.user_subscriptions (
    id bigint NOT NULL,
    user_id bigint,
    group_id bigint,
    daily_usage_usd numeric DEFAULT 0,
    weekly_usage_usd numeric DEFAULT 0,
    monthly_usage_usd numeric DEFAULT 0,
    deleted_at timestamp with time zone,
    updated_at timestamp with time zone,
    status character varying(20) DEFAULT 'active'::character varying NOT NULL,
    starts_at timestamp with time zone DEFAULT (clock_timestamp() - '1 day'::interval) NOT NULL,
    expires_at timestamp with time zone DEFAULT (clock_timestamp() + '30 days'::interval) NOT NULL
);


--
-- Name: users; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.users (
    id bigint NOT NULL,
    balance numeric DEFAULT 100 NOT NULL,
    deleted_at timestamp with time zone,
    updated_at timestamp with time zone
);


--
-- Name: usage_billing_dedup id; Type: DEFAULT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.usage_billing_dedup ALTER COLUMN id SET DEFAULT nextval('public.usage_billing_dedup_id_seq'::regclass);


--
-- Name: usage_logs id; Type: DEFAULT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.usage_logs ALTER COLUMN id SET DEFAULT nextval('public.usage_logs_id_seq'::regclass);


--
-- Name: accounts accounts_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.accounts
    ADD CONSTRAINT accounts_pkey PRIMARY KEY (id);


--
-- Name: groups groups_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.groups
    ADD CONSTRAINT groups_pkey PRIMARY KEY (id);


--
-- Name: usage_billing_dedup_archive usage_billing_dedup_archive_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.usage_billing_dedup_archive
    ADD CONSTRAINT usage_billing_dedup_archive_pkey PRIMARY KEY (id);


--
-- Name: usage_billing_dedup_archive usage_billing_dedup_archive_request_id_api_key_id_key; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.usage_billing_dedup_archive
    ADD CONSTRAINT usage_billing_dedup_archive_request_id_api_key_id_key UNIQUE (request_id, api_key_id);


--
-- Name: usage_billing_dedup usage_billing_dedup_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.usage_billing_dedup
    ADD CONSTRAINT usage_billing_dedup_pkey PRIMARY KEY (id);


--
-- Name: usage_billing_dedup usage_billing_dedup_request_id_api_key_id_key; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.usage_billing_dedup
    ADD CONSTRAINT usage_billing_dedup_request_id_api_key_id_key UNIQUE (request_id, api_key_id);


--
-- Name: usage_logs usage_logs_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.usage_logs
    ADD CONSTRAINT usage_logs_pkey PRIMARY KEY (id);


--
-- Name: usage_logs usage_logs_request_id_api_key_id_key; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.usage_logs
    ADD CONSTRAINT usage_logs_request_id_api_key_id_key UNIQUE (request_id, api_key_id);


--
-- Name: user_subscriptions user_subscriptions_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.user_subscriptions
    ADD CONSTRAINT user_subscriptions_pkey PRIMARY KEY (id);


--
-- Name: users users_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.users
    ADD CONSTRAINT users_pkey PRIMARY KEY (id);


--
-- PostgreSQL database dump complete
--

