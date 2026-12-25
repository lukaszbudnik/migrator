create schema if not exists ref;
create table if not exists ref.settings (
    key text primary key,
    value text not null
);
