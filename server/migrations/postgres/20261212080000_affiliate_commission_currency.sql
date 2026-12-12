ALTER TABLE affiliate_commissions ADD COLUMN currency varchar(3) NOT NULL DEFAULT '';
ALTER TABLE withdrawals ADD COLUMN currency varchar(3) NOT NULL DEFAULT '';
