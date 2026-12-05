import { Link } from 'react-router-dom';
import { ROUTES } from '../routes';

/**
 * The global pending-prices banner (#124): materialized rows are born gated
 * (and stay gated on any provider price change) until the admin accepts, and
 * an admin who never opens the catalog page must still see that work is
 * waiting. It shares the shell's banner slot with NoticeStack and
 * VersionBanner, shows on EVERY page for an admin whenever the count is
 * positive, and links to the model catalog where the accept doors live.
 * "Leave it gated" is the admin's no (#124 Decision 3) — the banner counts,
 * it never nags for a decision that is already made.
 */
export default function PriceGateBanner({ count }: { count: number | null }) {
  if (!count || count < 1) return null;
  return (
    <div className="banner banner-info price-gate-banner" role="status">
      <span>
        {/* Noun and verb agree off one check (#141): "1 materialized model
            awaits", "3 materialized models await". */}
        {count} materialized model{count === 1 ? ' awaits' : 's await'} price acceptance —{' '}
        <Link to={ROUTES.adminModels}>review in the model catalog</Link>
      </span>
    </div>
  );
}
