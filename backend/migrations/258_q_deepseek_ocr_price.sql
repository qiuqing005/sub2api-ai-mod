ALTER TABLE groups ADD COLUMN IF NOT EXISTS ocr_price_per_1k_pages DECIMAL(20,8)
    CHECK (ocr_price_per_1k_pages >= 0 AND ocr_price_per_1k_pages <> 'NaN'::numeric);
